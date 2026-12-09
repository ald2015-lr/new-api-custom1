/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package fingerprint

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// A Bitcoin attestation of an OpenTimestamps proof names a block height
// and commits to that block's merkle root. The block header is read from
// the log_btc_header_sources (Esplora APIs) and checked: its hash, its
// merkle root, its proof of work against a difficulty floor, and that at
// least two sources return the identical header.

// btcMaxTarget is the easiest proof-of-work target a header may claim,
// 2^190: it refuses cheaply forged low-difficulty headers, while mainnet
// targets are far lower.
var btcMaxTarget = new(big.Int).Lsh(big.NewInt(1), 190)

// btcHeaderSize is the size of a block header; btcReplyMaxBytes bounds a
// header source's reply (a block hash or a hex header).
const (
	btcHeaderSize    = 80
	btcReplyMaxBytes = 1 << 10
	btcMinSources    = 2
)

// Failure classes of VerifyBitcoinAttestation, stored as an anchor's
// last_error.
var (
	errBTCSourcesDisagree = errors.New("btc_sources_disagree")
	errBTCHeaderMismatch  = errors.New("btc_header_mismatch")
	errBTCProofOfWork     = errors.New("btc_proof_of_work")
)

// btcHeader is a parsed block header.
type btcHeader struct {
	// MerkleRoot is in internal byte order, as an attestation commits to it.
	MerkleRoot []byte
	Time       uint32
	Bits       uint32
	// Hash is the display (byte-reversed) hex of sha256d(header).
	Hash string
}

// parseBTCHeader parses an 80-byte block header.
func parseBTCHeader(raw []byte) (btcHeader, error) {
	if len(raw) != btcHeaderSize {
		return btcHeader{}, errBTCHeaderMismatch
	}
	first := sha256.Sum256(raw)
	second := sha256.Sum256(first[:])
	slices.Reverse(second[:])
	return btcHeader{
		MerkleRoot: slices.Clone(raw[36:68]),
		Time:       binary.LittleEndian.Uint32(raw[68:72]),
		Bits:       binary.LittleEndian.Uint32(raw[72:76]),
		Hash:       hex.EncodeToString(second[:]),
	}, nil
}

// btcCompactTarget decodes the compact target nBits; a negative or zero
// target is refused.
func btcCompactTarget(bits uint32) (*big.Int, error) {
	exponent, mantissa := bits>>24, bits&0x007fffff
	if bits&0x00800000 != 0 || mantissa == 0 {
		return nil, errBTCProofOfWork
	}
	target := new(big.Int).SetUint64(uint64(mantissa))
	if exponent <= 3 {
		target.Rsh(target, uint(8*(3-exponent)))
	} else {
		target.Lsh(target, uint(8*(exponent-3)))
	}
	if target.Sign() == 0 {
		return nil, errBTCProofOfWork
	}
	return target, nil
}

// checkBTCHeader checks a header a source returned for the block hash it
// named: the header hashes to that block, commits to merkleRoot, claims a
// target no easier than btcMaxTarget, and its hash meets that target.
func checkBTCHeader(h btcHeader, blockHash string, merkleRoot []byte) error {
	if h.Hash != blockHash || !bytes.Equal(h.MerkleRoot, merkleRoot) {
		return errBTCHeaderMismatch
	}
	target, err := btcCompactTarget(h.Bits)
	if err != nil {
		return err
	}
	hash, _ := new(big.Int).SetString(h.Hash, 16)
	if target.Cmp(btcMaxTarget) > 0 || hash == nil || hash.Cmp(target) > 0 {
		return errBTCProofOfWork
	}
	return nil
}

// VerifyBitcoinAttestation checks that the block at height commits to
// merkleRoot (internal byte order). Every header source is asked for the
// block hash at the height (GET {source}/block-height/{height}) and its
// header (GET {source}/block/{hash}/header), each request within 30
// seconds. Sources on at least two distinct hosts must answer, with the
// identical header, and the header must pass checkBTCHeader; a host listed
// twice counts once. A disagreement or a single answering host gives
// btc_sources_disagree, and the proof stays pending.
func VerifyBitcoinAttestation(ctx context.Context, height uint64, merkleRoot []byte) (OTSBitcoin, error) {
	sources := operation_setting.GetFingerprintSetting().BTCHeaderSources()
	var answered, answeredHosts []string
	var headers [][]byte
	var hashes []string
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return OTSBitcoin{}, err
		}
		parsed, err := url.Parse(source)
		if err != nil {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if slices.Contains(answeredHosts, host) {
			continue
		}
		hashText, err := btcSourceText(ctx, source+"/block-height/"+strconv.FormatUint(height, 10))
		if err != nil {
			continue
		}
		headerText, err := btcSourceText(ctx, source+"/block/"+hashText+"/header")
		if err != nil {
			continue
		}
		raw, err := hex.DecodeString(headerText)
		if err != nil {
			continue
		}
		answered = append(answered, source)
		answeredHosts = append(answeredHosts, host)
		headers = append(headers, raw)
		hashes = append(hashes, hashText)
	}
	if len(answered) < btcMinSources {
		return OTSBitcoin{}, errBTCSourcesDisagree
	}
	for i := range answered {
		if !bytes.Equal(headers[i], headers[0]) || hashes[i] != hashes[0] {
			return OTSBitcoin{}, errBTCSourcesDisagree
		}
	}
	header, err := parseBTCHeader(headers[0])
	if err != nil {
		return OTSBitcoin{}, err
	}
	if err := checkBTCHeader(header, hashes[0], merkleRoot); err != nil {
		return OTSBitcoin{}, err
	}
	return OTSBitcoin{
		Height:     height,
		BlockHash:  header.Hash,
		MerkleRoot: hex.EncodeToString(header.MerkleRoot),
		BlockTime:  int64(header.Time),
		Sources:    answered,
	}, nil
}

// btcSourceText GETs a short text reply of a header source: 200 with
// lower-case hex, surrounding white space removed.
func btcSourceText(ctx context.Context, rawURL string) (string, error) {
	reply, err := anchorFetch(ctx, http.MethodGet, rawURL, nil, nil, btcReplyMaxBytes)
	if err != nil {
		return "", err
	}
	if reply.Status != http.StatusOK {
		return "", errBTCHeaderMismatch
	}
	text := strings.ToLower(strings.TrimSpace(string(reply.Body)))
	if text == "" || strings.ContainsFunc(text, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
		return "", errBTCHeaderMismatch
	}
	return text, nil
}
