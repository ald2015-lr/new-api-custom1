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

package main

// btc.go checks the Bitcoin attestations of OpenTimestamps proofs against
// block headers: from Esplora header sources, at least two of them on
// distinct hosts returning the identical header, or offline from a headers
// file. A header must hash to the block it is served for, commit to the
// attested merkle root, claim a target no easier than the proof-of-work
// floor, and meet that target.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// btcMaxTarget is the easiest proof-of-work target a header may claim,
// 2^190: far above every mainnet target, far below what a forger can mine
// cheaply. Tests lower it to the regtest target.
var btcMaxTarget = new(big.Int).Lsh(big.NewInt(1), 190)

// defaultBTCSources are the Esplora header sources used without
// --btc-source or --btc-headers.
var defaultBTCSources = []string{"https://blockstream.info/api", "https://mempool.space/api"}

const btcHeaderLen = 80

// btcBlock is a checked block header.
type btcBlock struct {
	Height     uint64
	Hash       string
	MerkleRoot []byte
	Time       int64
	Sources    []string
}

// btcHeaders supplies the header of the block at a height.
type btcHeaders interface {
	header(ctx context.Context, height uint64) (raw []byte, hash string, sources []string, err error)
}

// offlineHeaders is a headers file: {"<height>": "<80-byte header hex>"}.
type offlineHeaders map[uint64][]byte

func loadOfflineHeaders(path string) (offlineHeaders, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var texts map[string]string
	if err := decodeJSON(data, &texts); err != nil {
		return nil, fmt.Errorf("the headers file %s is not a JSON object of hex headers: %w", path, err)
	}
	out := offlineHeaders{}
	for heightText, headerHex := range texts {
		height, err := strconv.ParseUint(heightText, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the headers file %s names the height %q", path, heightText)
		}
		raw, err := hex.DecodeString(strings.TrimSpace(headerHex))
		if err != nil || len(raw) != btcHeaderLen {
			return nil, fmt.Errorf("the headers file %s has no 80-byte hex header at height %d", path, height)
		}
		out[height] = raw
	}
	return out, nil
}

func (h offlineHeaders) header(_ context.Context, height uint64) ([]byte, string, []string, error) {
	raw, ok := h[height]
	if !ok {
		return nil, "", nil, incompletef("the headers file has no header at height %d", height)
	}
	return raw, blockHash(raw), []string{"headers file"}, nil
}

// esploraHeaders asks Esplora APIs: GET {source}/block-height/{height} for
// the block hash and GET {source}/block/{hash}/header for the header.
type esploraHeaders struct {
	f       *fetcher
	sources []string
}

func (e esploraHeaders) header(ctx context.Context, height uint64) ([]byte, string, []string, error) {
	var answered, hosts []string
	var headers [][]byte
	var hashes []string
	var failures []string
	for _, source := range e.sources {
		u, err := url.Parse(source)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if slices.Contains(hosts, host) {
			continue
		}
		hashText, err := e.text(ctx, strings.TrimRight(source, "/")+"/block-height/"+strconv.FormatUint(height, 10))
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		headerText, err := e.text(ctx, strings.TrimRight(source, "/")+"/block/"+hashText+"/header")
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		raw, err := hex.DecodeString(headerText)
		if err != nil {
			failures = append(failures, source+": the header is not hex")
			continue
		}
		answered, hosts = append(answered, source), append(hosts, host)
		headers, hashes = append(headers, raw), append(hashes, hashText)
	}
	if len(answered) < 2 {
		return nil, "", nil, incompletef("fewer than two header sources on distinct hosts answered for height %d: %s", height, strings.Join(failures, "; "))
	}
	for i := range answered {
		if !bytes.Equal(headers[i], headers[0]) || hashes[i] != hashes[0] {
			return nil, "", nil, fmt.Errorf("the header sources disagree on the block at height %d", height)
		}
	}
	return headers[0], hashes[0], answered, nil
}

// text GETs a short hex reply.
func (e esploraHeaders) text(ctx context.Context, rawURL string) (string, error) {
	body, err := e.f.get(ctx, rawURL)
	if err != nil {
		return "", err
	}
	text := strings.ToLower(strings.TrimSpace(string(body)))
	if text == "" || len(text) > 1024 || strings.ContainsFunc(text, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') }) {
		return "", fmt.Errorf("GET %s: not a hex reply", rawURL)
	}
	return text, nil
}

// blockHash is the display hex of sha256d(header), byte-reversed.
func blockHash(raw []byte) string {
	first := sha256.Sum256(raw)
	second := sha256.Sum256(first[:])
	slices.Reverse(second[:])
	return hex.EncodeToString(second[:])
}

// compactTarget decodes nBits; a negative or zero target is an error.
func compactTarget(bits uint32) (*big.Int, error) {
	exponent, mantissa := bits>>24, bits&0x007fffff
	if bits&0x00800000 != 0 || mantissa == 0 {
		return nil, errors.New("the header claims an invalid target")
	}
	target := new(big.Int).SetUint64(uint64(mantissa))
	if exponent <= 3 {
		target.Rsh(target, uint(8*(3-exponent)))
	} else {
		target.Lsh(target, uint(8*(exponent-3)))
	}
	if target.Sign() == 0 {
		return nil, errors.New("the header claims an invalid target")
	}
	return target, nil
}

// checkBTCHeader checks the header raw served for the block hash: it hashes
// to that block, commits to merkleRoot (internal byte order), claims a
// target no easier than btcMaxTarget and meets it.
func checkBTCHeader(raw []byte, hash string, merkleRoot []byte) (btcBlock, error) {
	if len(raw) != btcHeaderLen {
		return btcBlock{}, errors.New("the block header is not 80 bytes")
	}
	if got := blockHash(raw); got != hash {
		return btcBlock{}, fmt.Errorf("the header hashes to block %s, not %s", got, hash)
	}
	if !bytes.Equal(raw[36:68], merkleRoot) {
		return btcBlock{}, fmt.Errorf("block %s does not commit to the attested merkle root", hash)
	}
	target, err := compactTarget(binary.LittleEndian.Uint32(raw[72:76]))
	if err != nil {
		return btcBlock{}, err
	}
	if target.Cmp(btcMaxTarget) > 0 {
		return btcBlock{}, fmt.Errorf("block %s claims a target above the proof-of-work floor", hash)
	}
	value, _ := new(big.Int).SetString(hash, 16)
	if value == nil || value.Cmp(target) > 0 {
		return btcBlock{}, fmt.Errorf("block %s does not meet its target", hash)
	}
	return btcBlock{Hash: hash, MerkleRoot: slices.Clone(raw[36:68]), Time: int64(binary.LittleEndian.Uint32(raw[68:72]))}, nil
}

// otsResult is what an OpenTimestamps proof of a digest shows: the first
// verified Bitcoin block, or the pending calendars.
type otsResult struct {
	Block   *btcBlock
	Pending []string
}

// verifyOTSTimestamp walks the timestamp of digest to every Bitcoin
// attestation and checks each against headers, in height order; the first
// that verifies confirms the proof. A Bitcoin attestation that does not
// verify is an error; a proof with none is pending.
func verifyOTSTimestamp(ctx context.Context, timestamp, digest []byte, headers btcHeaders) (otsResult, error) {
	stamp, err := parseOTSTimestamp(timestamp, digest)
	if err != nil {
		return otsResult{}, err
	}
	if !bytes.Equal(stamp.serialize(nil), timestamp) {
		return otsResult{}, errors.New("the timestamp does not re-serialize to its stored bytes")
	}
	var result otsResult
	var bitcoin []otsLeaf
	for _, leaf := range stamp.leaves() {
		switch {
		case leaf.Att.Tag == otsTagPending:
			result.Pending = append(result.Pending, leaf.Att.URI)
		case leaf.Att.Tag == otsTagBitcoin && len(leaf.Msg) == sha256.Size:
			bitcoin = append(bitcoin, leaf)
		}
	}
	slices.SortStableFunc(bitcoin, func(a, b otsLeaf) int {
		switch {
		case a.Att.Height < b.Att.Height:
			return -1
		case a.Att.Height > b.Att.Height:
			return 1
		}
		return 0
	})
	var firstErr error
	for _, leaf := range bitcoin {
		raw, hash, sources, err := headers.header(ctx, leaf.Att.Height)
		if err == nil {
			var block btcBlock
			if block, err = checkBTCHeader(raw, hash, leaf.Msg); err == nil {
				block.Height, block.Sources = leaf.Att.Height, sources
				result.Block = &block
				return result, nil
			}
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("the Bitcoin attestation at height %d: %w", leaf.Att.Height, err)
		}
	}
	if firstErr != nil {
		return otsResult{}, firstErr
	}
	return result, nil
}
