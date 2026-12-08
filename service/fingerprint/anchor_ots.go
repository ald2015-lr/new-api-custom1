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
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"gorm.io/gorm"
)

// OpenTimestamps anchoring (spec §12.5) with an own standard-library
// implementation of the proof format, the serialization of the reference
// python-opentimestamps client: a timestamp is a tree whose root is the
// anchored digest, whose edges are operations on the message (hashes,
// append, prepend) and whose leaves are attestations. A calendar first
// answers with a pending attestation (a promise to put a commitment into a
// Bitcoin block); the upgrade fetched later from that calendar leads from
// the commitment to a Bitcoin block header's merkle root.

// Operation tags.
const (
	otsOpSHA1      byte = 0x02
	otsOpRIPEMD160 byte = 0x03
	otsOpSHA256    byte = 0x08
	otsOpKeccak256 byte = 0x67
	otsOpAppend    byte = 0xf0
	otsOpPrepend   byte = 0xf1
	otsOpReverse   byte = 0xf2
	otsOpHexlify   byte = 0xf3
)

// Attestation tags (8 bytes each). Other tags are kept as unknown
// attestations, byte for byte.
var (
	otsAttPending = [8]byte{0x83, 0xdf, 0xe3, 0x0d, 0x2e, 0xf9, 0x0c, 0x8e}
	otsAttBitcoin = [8]byte{0x05, 0x88, 0x96, 0x0d, 0x73, 0xd7, 0x19, 0x01}
)

// otsMagic starts a detached timestamp file (.ots).
var otsMagic = []byte("\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94")

// Limits of the format: the longest message and op argument, the deepest
// tree, the longest pending URI and the longest attestation payload.
const (
	otsMaxMsg        = 4096
	otsMaxDepth      = 256
	otsMaxURILength  = 1000
	otsMaxPayloadLen = 8192
)

// Reply caps and the OTS timing: the first upgrade is tried 6 hours after
// the submission, a pending proof again every 2 hours; a proof still pending
// after 48 hours is reported once, and given up after 14 days.
const (
	otsSubmitMaxBytes    = 16 << 10
	otsUpgradeMaxBytes   = 64 << 10
	otsFirstUpgradeDelay = 6 * 3600
	otsUpgradeRetryDelay = 2 * 3600
	otsUnconfirmedAfter  = 48 * 3600
	otsGiveUpAfter       = 14 * 24 * 3600
)

const otsMediaType = "application/vnd.opentimestamps.v1"

// errOTSUnsupportedOp marks an op whose hash the standard library lacks:
// the messages below it are unknown, so attestations there cannot be
// verified, but the proof still parses and serializes.
var errOTSUnsupportedOp = errors.New("ots: the op needs a hash outside the standard library")

// otsOp is one operation; Arg is set for append and prepend only.
type otsOp struct {
	Tag byte
	Arg []byte
}

// apply returns the op's result on msg; a nil msg (below an unsupported op)
// gives errOTSUnsupportedOp.
func (o otsOp) apply(msg []byte) ([]byte, error) {
	if msg == nil {
		return nil, errOTSUnsupportedOp
	}
	var out []byte
	switch o.Tag {
	case otsOpSHA256:
		sum := sha256.Sum256(msg)
		out = sum[:]
	case otsOpSHA1:
		sum := sha1.Sum(msg)
		out = sum[:]
	case otsOpRIPEMD160, otsOpKeccak256:
		return nil, errOTSUnsupportedOp
	case otsOpAppend:
		out = append(slices.Clone(msg), o.Arg...)
	case otsOpPrepend:
		out = append(slices.Clone(o.Arg), msg...)
	case otsOpReverse:
		out = slices.Clone(msg)
		slices.Reverse(out)
	case otsOpHexlify:
		out = []byte(hex.EncodeToString(msg))
	default:
		return nil, fmt.Errorf("ots: unknown op 0x%02x", o.Tag)
	}
	if len(out) > otsMaxMsg {
		return nil, fmt.Errorf("ots: the result of op 0x%02x is %d bytes, more than %d", o.Tag, len(out), otsMaxMsg)
	}
	return out, nil
}

// otsAttestation is one attestation: its tag and payload, with the URI of
// a pending attestation and the block height of a Bitcoin one decoded.
type otsAttestation struct {
	Tag     [8]byte
	Payload []byte
	URI     string
	Height  uint64
}

// otsStamp is a node of a timestamp: its message (nil below an unsupported
// op), its attestations and its outgoing operations.
type otsStamp struct {
	Msg          []byte
	Attestations []otsAttestation
	Edges        []otsEdge
}

type otsEdge struct {
	Op   otsOp
	Next *otsStamp
}

// otsReader reads the binary proof format.
type otsReader struct {
	b   []byte
	off int
}

func (r *otsReader) byte1() (byte, error) {
	if r.off >= len(r.b) {
		return 0, errors.New("ots: truncated")
	}
	c := r.b[r.off]
	r.off++
	return c, nil
}

func (r *otsReader) bytesN(n int) ([]byte, error) {
	if n < 0 || r.off+n > len(r.b) {
		return nil, errors.New("ots: truncated")
	}
	out := r.b[r.off : r.off+n]
	r.off += n
	return out, nil
}

// varuint reads an unsigned LEB128 integer.
func (r *otsReader) varuint() (uint64, error) {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		c, err := r.byte1()
		if err != nil {
			return 0, err
		}
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return v, nil
		}
	}
	return 0, errors.New("ots: varuint overflow")
}

func (r *otsReader) varbytes(maxLen int) ([]byte, error) {
	n, err := r.varuint()
	if err != nil {
		return nil, err
	}
	if n > uint64(maxLen) {
		return nil, fmt.Errorf("ots: varbytes length %d is more than %d", n, maxLen)
	}
	return r.bytesN(int(n))
}

func (r *otsReader) attestation() (otsAttestation, error) {
	var a otsAttestation
	tag, err := r.bytesN(8)
	if err != nil {
		return a, err
	}
	copy(a.Tag[:], tag)
	payload, err := r.varbytes(otsMaxPayloadLen)
	if err != nil {
		return a, err
	}
	a.Payload = slices.Clone(payload)
	inner := &otsReader{b: a.Payload}
	var canonical bytes.Buffer
	switch a.Tag {
	case otsAttPending:
		uri, err := inner.varbytes(otsMaxURILength)
		if err != nil {
			return a, fmt.Errorf("ots: pending uri: %w", err)
		}
		for _, c := range uri {
			legal := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || bytes.IndexByte([]byte("._/:-"), c) >= 0
			if !legal {
				return a, fmt.Errorf("ots: pending uri has the illegal character %q", c)
			}
		}
		a.URI = string(uri)
		putOTSVarbytes(&canonical, uri)
	case otsAttBitcoin:
		if a.Height, err = inner.varuint(); err != nil {
			return a, err
		}
		putOTSVaruint(&canonical, a.Height)
	default:
		// An unknown attestation is kept byte for byte.
		return a, nil
	}
	// As the reference client, a known attestation must use its whole
	// payload, and is written again from its URI or height.
	if inner.off != len(inner.b) {
		return a, errors.New("ots: trailing bytes in attestation payload")
	}
	a.Payload = canonical.Bytes()
	return a, nil
}

func (r *otsReader) op(tag byte) (otsOp, error) {
	o := otsOp{Tag: tag}
	switch tag {
	case otsOpAppend, otsOpPrepend:
		arg, err := r.varbytes(otsMaxMsg)
		if err != nil {
			return o, err
		}
		if len(arg) == 0 {
			return o, errors.New("ots: empty append or prepend argument")
		}
		o.Arg = slices.Clone(arg)
	case otsOpSHA1, otsOpRIPEMD160, otsOpSHA256, otsOpKeccak256, otsOpReverse, otsOpHexlify:
	default:
		return o, fmt.Errorf("ots: unknown op tag 0x%02x at offset %d", tag, r.off-1)
	}
	return o, nil
}

// stamp reads the timestamp of msg: items separated by 0xff fork markers,
// where 0x00 starts an attestation and any other tag an op followed by the
// timestamp of its result.
func (r *otsReader) stamp(msg []byte, depth int) (*otsStamp, error) {
	if depth > otsMaxDepth {
		return nil, errors.New("ots: the proof is nested too deeply")
	}
	s := &otsStamp{Msg: msg}
	tag, err := r.byte1()
	if err != nil {
		return nil, err
	}
	for tag == 0xff {
		item, err := r.byte1()
		if err != nil {
			return nil, err
		}
		if err := r.stampItem(s, item, depth); err != nil {
			return nil, err
		}
		if tag, err = r.byte1(); err != nil {
			return nil, err
		}
	}
	if err := r.stampItem(s, tag, depth); err != nil {
		return nil, err
	}
	return s, nil
}

// stampItem reads one attestation or op of s.
func (r *otsReader) stampItem(s *otsStamp, tag byte, depth int) error {
	if tag == 0x00 {
		a, err := r.attestation()
		if err != nil {
			return err
		}
		s.Attestations = append(s.Attestations, a)
		return nil
	}
	o, err := r.op(tag)
	if err != nil {
		return err
	}
	next, err := o.apply(s.Msg)
	if err != nil && !errors.Is(err, errOTSUnsupportedOp) {
		return err
	}
	sub, err := r.stamp(next, depth+1)
	if err != nil {
		return err
	}
	s.Edges = append(s.Edges, otsEdge{Op: o, Next: sub})
	return nil
}

// parseOTSStamp parses a serialized timestamp of msg, such as a calendar
// reply; every byte must be used.
func parseOTSStamp(data, msg []byte) (*otsStamp, error) {
	r := &otsReader{b: data}
	s, err := r.stamp(msg, 0)
	if err != nil {
		return nil, err
	}
	if r.off != len(data) {
		return nil, fmt.Errorf("ots: %d trailing bytes", len(data)-r.off)
	}
	return s, nil
}

// parseOTSFile parses a detached .ots file of a SHA-256 digest: the magic,
// major version 1, the sha256 file hash op, the digest and its timestamp.
func parseOTSFile(data []byte) (digest []byte, s *otsStamp, err error) {
	r := &otsReader{b: data}
	magic, err := r.bytesN(len(otsMagic))
	if err != nil || !bytes.Equal(magic, otsMagic) {
		return nil, nil, errors.New("ots: bad magic")
	}
	if version, err := r.varuint(); err != nil || version != 1 {
		return nil, nil, fmt.Errorf("ots: unsupported major version %d", version)
	}
	if hashOp, err := r.byte1(); err != nil || hashOp != otsOpSHA256 {
		return nil, nil, errors.New("ots: the file hash op is not sha256")
	}
	if digest, err = r.bytesN(sha256.Size); err != nil {
		return nil, nil, err
	}
	digest = slices.Clone(digest)
	if s, err = r.stamp(digest, 0); err != nil {
		return nil, nil, err
	}
	if r.off != len(data) {
		return nil, nil, fmt.Errorf("ots: %d trailing bytes", len(data)-r.off)
	}
	return digest, s, nil
}

func putOTSVaruint(w *bytes.Buffer, v uint64) {
	for v >= 0x80 {
		w.WriteByte(byte(v) | 0x80)
		v >>= 7
	}
	w.WriteByte(byte(v))
}

func putOTSVarbytes(w *bytes.Buffer, b []byte) {
	putOTSVaruint(w, uint64(len(b)))
	w.Write(b)
}

// serialize writes s as the reference client does: attestations first,
// then ops, each sorted, with a 0xff fork marker before every item but the
// last. Attestations are ordered by tag, then pending ones by URI, Bitcoin
// ones by height and unknown ones by payload; ops by tag, then argument.
func (s *otsStamp) serialize(w *bytes.Buffer) {
	attestations := slices.Clone(s.Attestations)
	slices.SortFunc(attestations, func(a, b otsAttestation) int {
		if c := bytes.Compare(a.Tag[:], b.Tag[:]); c != 0 {
			return c
		}
		switch a.Tag {
		case otsAttPending:
			return strings.Compare(a.URI, b.URI)
		case otsAttBitcoin:
			return cmp.Compare(a.Height, b.Height)
		}
		return bytes.Compare(a.Payload, b.Payload)
	})
	edges := slices.Clone(s.Edges)
	slices.SortFunc(edges, func(a, b otsEdge) int {
		if a.Op.Tag != b.Op.Tag {
			return int(a.Op.Tag) - int(b.Op.Tag)
		}
		return bytes.Compare(a.Op.Arg, b.Op.Arg)
	})
	for i, a := range attestations {
		if i < len(attestations)-1 || len(edges) > 0 {
			w.WriteByte(0xff)
		}
		w.WriteByte(0x00)
		w.Write(a.Tag[:])
		putOTSVarbytes(w, a.Payload)
	}
	for i, e := range edges {
		if i < len(edges)-1 {
			w.WriteByte(0xff)
		}
		w.WriteByte(e.Op.Tag)
		if e.Op.Tag == otsOpAppend || e.Op.Tag == otsOpPrepend {
			putOTSVarbytes(w, e.Op.Arg)
		}
		e.Next.serialize(w)
	}
}

// bytes returns the serialized timestamp.
func (s *otsStamp) bytes() []byte {
	var w bytes.Buffer
	s.serialize(&w)
	return w.Bytes()
}

// otsFile returns the detached .ots file of a SHA-256 digest and its
// timestamp s.
func otsFile(digest []byte, s *otsStamp) []byte {
	var w bytes.Buffer
	w.Write(otsMagic)
	putOTSVaruint(&w, 1)
	w.WriteByte(otsOpSHA256)
	w.Write(digest)
	s.serialize(&w)
	return w.Bytes()
}

// merge folds other, a timestamp of the same message, into s.
func (s *otsStamp) merge(other *otsStamp) {
	for _, a := range other.Attestations {
		if !slices.ContainsFunc(s.Attestations, func(b otsAttestation) bool {
			return a.Tag == b.Tag && bytes.Equal(a.Payload, b.Payload)
		}) {
			s.Attestations = append(s.Attestations, a)
		}
	}
	for _, e := range other.Edges {
		i := slices.IndexFunc(s.Edges, func(f otsEdge) bool {
			return f.Op.Tag == e.Op.Tag && bytes.Equal(f.Op.Arg, e.Op.Arg)
		})
		if i < 0 {
			s.Edges = append(s.Edges, e)
			continue
		}
		s.Edges[i].Next.merge(e.Next)
	}
}

// find returns the first node, depth first, whose message is msg.
func (s *otsStamp) find(msg []byte) *otsStamp {
	if s.Msg != nil && bytes.Equal(s.Msg, msg) {
		return s
	}
	for _, e := range s.Edges {
		if n := e.Next.find(msg); n != nil {
			return n
		}
	}
	return nil
}

// otsLeaf is one attestation with the message it attests (nil below an
// unsupported op).
type otsLeaf struct {
	Msg []byte
	Att otsAttestation
}

// leaves returns every attestation of the tree, depth first.
func (s *otsStamp) leaves() []otsLeaf {
	var out []otsLeaf
	for _, a := range s.Attestations {
		out = append(out, otsLeaf{Msg: s.Msg, Att: a})
	}
	for _, e := range s.Edges {
		out = append(out, e.Next.leaves()...)
	}
	return out
}

// OTSReceipt is the receipt of an OpenTimestamps anchor (fp_anchors.receipt):
// the verbatim calendar reply, the timestamp of the digest (the reply,
// merged with every upgrade fetched since), its pending attestations and,
// once confirmed, the Bitcoin block that confirms it. Binary data is
// base64, never text.
type OTSReceipt struct {
	Calendar     string       `json:"calendar"`
	SubmittedAt  int64        `json:"submitted_at"`
	ReceiptB64   string       `json:"receipt_b64"`
	TimestampB64 string       `json:"timestamp_b64"`
	Pending      []OTSPending `json:"pending"`
	Bitcoin      *OTSBitcoin  `json:"bitcoin,omitempty"`
}

// OTSPending is a pending attestation: the calendar that promised it and
// the commitment it promised to anchor.
type OTSPending struct {
	URI           string `json:"uri"`
	CommitmentHex string `json:"commitment_hex"`
}

// OTSBitcoin is the Bitcoin block that confirms a proof, with the header
// sources that agreed on it.
type OTSBitcoin struct {
	Height     uint64   `json:"height"`
	BlockHash  string   `json:"block_hash"`
	MerkleRoot string   `json:"merkle_root"`
	BlockTime  int64    `json:"block_time"`
	Sources    []string `json:"sources"`
}

// pending returns the pending attestations of s, in tree order.
func (s *otsStamp) pending() []OTSPending {
	pending := []OTSPending{}
	for _, leaf := range s.leaves() {
		if leaf.Att.Tag == otsAttPending && leaf.Msg != nil {
			pending = append(pending, OTSPending{URI: leaf.Att.URI, CommitmentHex: hex.EncodeToString(leaf.Msg)})
		}
	}
	return pending
}

// SubmitOTS submits digest to the calendar (an https origin) and returns
// the receipt to store: POST {calendar}/digest with the 32 raw bytes, a
// reply of at most 16 KiB within 30 seconds that must parse as a timestamp
// of digest holding at least one pending attestation.
func SubmitOTS(ctx context.Context, calendar string, digest [32]byte) ([]byte, error) {
	header := http.Header{"Accept": {otsMediaType}, "Content-Type": {"application/x-www-form-urlencoded"}}
	reply, err := anchorFetch(ctx, http.MethodPost, calendar+"/digest", header, digest[:], otsSubmitMaxBytes)
	if err != nil {
		return nil, err
	}
	if reply.Status != http.StatusOK {
		return nil, fmt.Errorf("ots: calendar %s answered %d", calendar, reply.Status)
	}
	stamp, err := parseOTSStamp(reply.Body, digest[:])
	if err != nil {
		return nil, err
	}
	pending := stamp.pending()
	if len(pending) == 0 {
		return nil, fmt.Errorf("ots: calendar %s gave no pending attestation", calendar)
	}
	return common.Marshal(OTSReceipt{
		Calendar:     calendar,
		SubmittedAt:  CurrentDeps().Now().Unix(),
		ReceiptB64:   base64.StdEncoding.EncodeToString(reply.Body),
		TimestampB64: base64.StdEncoding.EncodeToString(stamp.bytes()),
		Pending:      pending,
	})
}

// UpgradeOTS asks for the upgrade of every pending attestation of the
// pending OTS anchor a and merges what it gets into the stored timestamp.
// A pending URI comes from a calendar's reply, so it is contacted only when
// it is the calendar the digest was submitted to, or an https origin whose
// host is in log_ots_upgrade_hosts: GET {uri}/timestamp/{commitment hex},
// at most 64 KiB within 30 seconds. Once a Bitcoin attestation verifies
// against the block headers of the header sources (VerifyBitcoinAttestation)
// the anchor is confirmed at the block's time; otherwise it stays pending
// and is tried again in 2 hours. changed reports whether the stored
// timestamp grew or the anchor was confirmed; the row and a are updated.
func UpgradeOTS(ctx context.Context, a *model.FpAnchor) (changed bool, err error) {
	if a.Kind != model.FpAnchorKindOTS || a.Status != model.FpAnchorStatusPending {
		return false, fmt.Errorf("fingerprint: anchor %d is not a pending OpenTimestamps anchor", a.Id)
	}
	var receipt OTSReceipt
	if err := common.UnmarshalJsonStr(string(a.Receipt), &receipt); err != nil {
		return false, fmt.Errorf("fingerprint: the receipt of anchor %d: %w", a.Id, err)
	}
	digest, err := hex.DecodeString(a.Digest)
	if err != nil || len(digest) != sha256.Size {
		return false, fmt.Errorf("fingerprint: anchor %d has no SHA-256 digest", a.Id)
	}
	stored, err := base64.StdEncoding.DecodeString(receipt.TimestampB64)
	if err != nil {
		return false, fmt.Errorf("fingerprint: the timestamp of anchor %d: %w", a.Id, err)
	}
	stamp, err := parseOTSStamp(stored, digest)
	if err != nil {
		return false, fmt.Errorf("fingerprint: the timestamp of anchor %d: %w", a.Id, err)
	}

	s := operation_setting.GetFingerprintSetting()
	hosts := s.OTSUpgradeHosts()
	var problems []string
	asked := map[string]bool{}
	for _, leaf := range stamp.leaves() {
		if leaf.Att.Tag != otsAttPending || leaf.Msg == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		base, ok := otsUpgradeBase(leaf.Att.URI, a.Target, hosts)
		if !ok {
			problems = append(problems, "pending_uri_not_allowed")
			continue
		}
		commitment := hex.EncodeToString(leaf.Msg)
		if asked[base+"/"+commitment] {
			continue
		}
		asked[base+"/"+commitment] = true
		reply, err := anchorFetch(ctx, http.MethodGet, base+"/timestamp/"+commitment, http.Header{"Accept": {otsMediaType}}, nil, otsUpgradeMaxBytes)
		switch {
		case err != nil:
			problems = append(problems, "transport")
			continue
		case reply.Status == http.StatusNotFound:
			// Not in a block yet ("Pending confirmation in Bitcoin blockchain").
			continue
		case reply.Status != http.StatusOK:
			problems = append(problems, fmt.Sprintf("http_%d", reply.Status))
			continue
		}
		upgrade, err := parseOTSStamp(reply.Body, leaf.Msg)
		if err != nil {
			problems = append(problems, "malformed_upgrade")
			continue
		}
		if node := stamp.find(leaf.Msg); node != nil {
			node.merge(upgrade)
		}
	}
	merged := stamp.bytes()
	changed = !bytes.Equal(merged, stored)
	receipt.TimestampB64 = base64.StdEncoding.EncodeToString(merged)
	receipt.Pending = stamp.pending()

	var bitcoin []otsLeaf
	for _, leaf := range stamp.leaves() {
		if leaf.Att.Tag == otsAttBitcoin && len(leaf.Msg) == sha256.Size {
			bitcoin = append(bitcoin, leaf)
		}
	}
	slices.SortFunc(bitcoin, func(x, y otsLeaf) int { return cmp.Compare(x.Att.Height, y.Att.Height) })
	for _, leaf := range bitcoin {
		block, err := VerifyBitcoinAttestation(ctx, leaf.Att.Height, leaf.Msg)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		receipt.Bitcoin = &block
		break
	}

	now := CurrentDeps().Now().Unix()
	slices.Sort(problems)
	fields := map[string]any{"last_error": strings.Join(slices.Compact(problems), "; ")}
	if receipt.Bitcoin != nil {
		fields["status"] = model.FpAnchorStatusConfirmed
		fields["confirmed_at"] = receipt.Bitcoin.BlockTime
		fields["last_error"] = ""
		changed = true
	} else {
		fields["next_attempt_at"] = now + otsUpgradeRetryDelay
	}
	text, err := common.Marshal(receipt)
	if err != nil {
		return false, err
	}
	fields["receipt"] = model.LongText(text)
	moved, err := model.UpdateFpAnchor(a.Id, model.FpAnchorStatusPending, fields)
	if err != nil || !moved {
		return false, err
	}
	a.Receipt = model.LongText(text)
	a.LastError = fields["last_error"].(string)
	if receipt.Bitcoin != nil {
		a.Status, a.ConfirmedAt = model.FpAnchorStatusConfirmed, receipt.Bitcoin.BlockTime
	} else {
		a.NextAttemptAt = now + otsUpgradeRetryDelay
	}
	return changed, nil
}

// otsUpgradeBase returns the origin an upgrade of a pending attestation
// with uri may be fetched from: uri itself when it is the calendar the
// digest was submitted to, or an https origin on port 443 whose host is in
// hosts. Anything else (another scheme, a port, a path, credentials, a host
// off the list) is never contacted.
func otsUpgradeBase(uri, calendar string, hosts []string) (string, bool) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" ||
		parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") ||
		(parsed.Port() != "" && parsed.Port() != "443") {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	base := "https://" + host
	if base == strings.ToLower(calendar) || slices.Contains(hosts, host) {
		return base, true
	}
	return "", false
}

// errAnchorWithoutOTS refuses the .ots file of an anchor that has none.
func errAnchorWithoutOTS(id int64) error {
	return common.NewMessage("Anchor {{id}} has no OpenTimestamps proof", map[string]any{"id": id})
}

// LogAnchorOTSFile returns the detached .ots file of the OpenTimestamps
// anchor id: the magic, version 1, the sha256 file hash op, the anchored
// digest and the stored timestamp with every upgrade merged in. It is made
// on request; only the timestamp is stored.
func LogAnchorOTSFile(id int64) ([]byte, error) {
	a, err := model.GetFpAnchor(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errAnchorWithoutOTS(id)
	}
	if err != nil {
		return nil, err
	}
	if a.Kind != model.FpAnchorKindOTS || a.Receipt == "" {
		return nil, errAnchorWithoutOTS(id)
	}
	var receipt OTSReceipt
	if err := common.UnmarshalJsonStr(string(a.Receipt), &receipt); err != nil {
		return nil, fmt.Errorf("fingerprint: the receipt of anchor %d: %w", id, err)
	}
	digest, err := hex.DecodeString(a.Digest)
	if err != nil || len(digest) != sha256.Size {
		return nil, fmt.Errorf("fingerprint: anchor %d has no SHA-256 digest", id)
	}
	stored, err := base64.StdEncoding.DecodeString(receipt.TimestampB64)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: the timestamp of anchor %d: %w", id, err)
	}
	stamp, err := parseOTSStamp(stored, digest)
	if err != nil {
		return nil, fmt.Errorf("fingerprint: the timestamp of anchor %d: %w", id, err)
	}
	return otsFile(digest, stamp), nil
}
