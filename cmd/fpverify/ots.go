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

// ots.go reads OpenTimestamps proofs: the binary timestamp format (ops
// sha256, sha1, append, prepend, reverse and hexlify are applied; ripemd160
// and keccak256 parse but leave the messages below them unknown), its
// pending and Bitcoin attestations, and the reference client's
// serialization, so a stored proof can be checked to re-serialize to the
// same bytes.

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	otsSHA1      byte = 0x02
	otsRIPEMD160 byte = 0x03
	otsSHA256    byte = 0x08
	otsKeccak256 byte = 0x67
	otsAppend    byte = 0xf0
	otsPrepend   byte = 0xf1
	otsReverse   byte = 0xf2
	otsHexlify   byte = 0xf3

	otsMaxMessage    = 4096
	otsMaxDepth      = 256
	otsMaxURI        = 1000
	otsMaxAttPayload = 8192
)

var (
	otsTagPending = [8]byte{0x83, 0xdf, 0xe3, 0x0d, 0x2e, 0xf9, 0x0c, 0x8e}
	otsTagBitcoin = [8]byte{0x05, 0x88, 0x96, 0x0d, 0x73, 0xd7, 0x19, 0x01}
	otsFileMagic  = []byte("\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94")
)

// otsReceipt is the receipt of an OpenTimestamps anchor, as the log's
// anchors view serves it.
type otsReceipt struct {
	Calendar     string `json:"calendar"`
	SubmittedAt  int64  `json:"submitted_at"`
	ReceiptB64   string `json:"receipt_b64"`
	TimestampB64 string `json:"timestamp_b64"`
	Pending      []struct {
		URI           string `json:"uri"`
		CommitmentHex string `json:"commitment_hex"`
	} `json:"pending"`
	Bitcoin *struct {
		Height     uint64 `json:"height"`
		BlockHash  string `json:"block_hash"`
		MerkleRoot string `json:"merkle_root"`
		BlockTime  int64  `json:"block_time"`
	} `json:"bitcoin"`
}

// otsAttestation is a pending attestation (URI), a Bitcoin one (height) or
// an unknown one kept byte for byte.
type otsAttestation struct {
	Tag     [8]byte
	Payload []byte
	URI     string
	Height  uint64
}

type otsOperation struct {
	Tag byte
	Arg []byte
}

// otsNode is a node of a timestamp: its message (nil below an op fpverify
// cannot compute), its attestations and its operations.
type otsNode struct {
	Msg          []byte
	Attestations []otsAttestation
	Edges        []otsEdge
}

type otsEdge struct {
	Op   otsOperation
	Next *otsNode
}

var errOTSUnknownMessage = errors.New("ots: the message is below an op fpverify cannot compute")

func (o otsOperation) apply(msg []byte) ([]byte, error) {
	if msg == nil {
		return nil, errOTSUnknownMessage
	}
	var out []byte
	switch o.Tag {
	case otsSHA256:
		sum := sha256.Sum256(msg)
		out = sum[:]
	case otsSHA1:
		sum := sha1.Sum(msg)
		out = sum[:]
	case otsRIPEMD160, otsKeccak256:
		return nil, errOTSUnknownMessage
	case otsAppend:
		out = slices.Concat(msg, o.Arg)
	case otsPrepend:
		out = slices.Concat(o.Arg, msg)
	case otsReverse:
		out = slices.Clone(msg)
		slices.Reverse(out)
	case otsHexlify:
		out = []byte(hex.EncodeToString(msg))
	default:
		return nil, fmt.Errorf("ots: unknown op 0x%02x", o.Tag)
	}
	if len(out) > otsMaxMessage {
		return nil, fmt.Errorf("ots: op 0x%02x gives %d bytes, more than %d", o.Tag, len(out), otsMaxMessage)
	}
	return out, nil
}

type otsDecoder struct {
	b   []byte
	off int
}

func (d *otsDecoder) readByte() (byte, error) {
	if d.off >= len(d.b) {
		return 0, errors.New("ots: truncated")
	}
	c := d.b[d.off]
	d.off++
	return c, nil
}

func (d *otsDecoder) readN(n int) ([]byte, error) {
	if n < 0 || d.off+n > len(d.b) {
		return nil, errors.New("ots: truncated")
	}
	out := d.b[d.off : d.off+n]
	d.off += n
	return out, nil
}

// readVaruint reads an unsigned LEB128 integer.
func (d *otsDecoder) readVaruint() (uint64, error) {
	var v uint64
	for shift := uint(0); shift < 64; shift += 7 {
		c, err := d.readByte()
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

func (d *otsDecoder) readVarbytes(maxLen int) ([]byte, error) {
	n, err := d.readVaruint()
	if err != nil {
		return nil, err
	}
	if n > uint64(maxLen) {
		return nil, fmt.Errorf("ots: %d bytes where at most %d are allowed", n, maxLen)
	}
	return d.readN(int(n))
}

func (d *otsDecoder) attestation() (otsAttestation, error) {
	var a otsAttestation
	tag, err := d.readN(8)
	if err != nil {
		return a, err
	}
	copy(a.Tag[:], tag)
	payload, err := d.readVarbytes(otsMaxAttPayload)
	if err != nil {
		return a, err
	}
	a.Payload = slices.Clone(payload)
	inner := &otsDecoder{b: a.Payload}
	switch a.Tag {
	case otsTagPending:
		uri, err := inner.readVarbytes(otsMaxURI)
		if err != nil {
			return a, err
		}
		for _, c := range uri {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._/:-", c) >= 0) {
				return a, fmt.Errorf("ots: the pending URI holds %q", c)
			}
		}
		a.URI = string(uri)
		a.Payload = appendVarbytes(nil, uri)
	case otsTagBitcoin:
		if a.Height, err = inner.readVaruint(); err != nil {
			return a, err
		}
		a.Payload = appendVaruint(nil, a.Height)
	default:
		return a, nil
	}
	if inner.off != len(inner.b) {
		return a, errors.New("ots: trailing bytes in an attestation")
	}
	return a, nil
}

func (d *otsDecoder) operation(tag byte) (otsOperation, error) {
	o := otsOperation{Tag: tag}
	switch tag {
	case otsAppend, otsPrepend:
		arg, err := d.readVarbytes(otsMaxMessage)
		if err != nil {
			return o, err
		}
		if len(arg) == 0 {
			return o, errors.New("ots: an empty append or prepend argument")
		}
		o.Arg = slices.Clone(arg)
	case otsSHA1, otsRIPEMD160, otsSHA256, otsKeccak256, otsReverse, otsHexlify:
	default:
		return o, fmt.Errorf("ots: unknown op 0x%02x", tag)
	}
	return o, nil
}

// node reads the timestamp of msg: items separated by 0xff fork markers;
// 0x00 starts an attestation, any other tag an op and the timestamp of its
// result.
func (d *otsDecoder) node(msg []byte, depth int) (*otsNode, error) {
	if depth > otsMaxDepth {
		return nil, errors.New("ots: nested too deeply")
	}
	n := &otsNode{Msg: msg}
	tag, err := d.readByte()
	if err != nil {
		return nil, err
	}
	for tag == 0xff {
		item, err := d.readByte()
		if err != nil {
			return nil, err
		}
		if err := d.item(n, item, depth); err != nil {
			return nil, err
		}
		if tag, err = d.readByte(); err != nil {
			return nil, err
		}
	}
	if err := d.item(n, tag, depth); err != nil {
		return nil, err
	}
	return n, nil
}

func (d *otsDecoder) item(n *otsNode, tag byte, depth int) error {
	if tag == 0x00 {
		a, err := d.attestation()
		if err != nil {
			return err
		}
		n.Attestations = append(n.Attestations, a)
		return nil
	}
	o, err := d.operation(tag)
	if err != nil {
		return err
	}
	next, err := o.apply(n.Msg)
	if err != nil && !errors.Is(err, errOTSUnknownMessage) {
		return err
	}
	child, err := d.node(next, depth+1)
	if err != nil {
		return err
	}
	n.Edges = append(n.Edges, otsEdge{Op: o, Next: child})
	return nil
}

// parseOTSTimestamp parses the serialized timestamp of msg; every byte
// must be used.
func parseOTSTimestamp(data, msg []byte) (*otsNode, error) {
	d := &otsDecoder{b: data}
	n, err := d.node(slices.Clone(msg), 0)
	if err != nil {
		return nil, err
	}
	if d.off != len(data) {
		return nil, fmt.Errorf("ots: %d trailing bytes", len(data)-d.off)
	}
	return n, nil
}

// parseOTSFile parses a detached .ots file of a SHA-256 digest.
func parseOTSFile(data []byte) ([]byte, *otsNode, error) {
	d := &otsDecoder{b: data}
	magic, err := d.readN(len(otsFileMagic))
	if err != nil || !bytes.Equal(magic, otsFileMagic) {
		return nil, nil, errors.New("ots: not a timestamp file")
	}
	if major, err := d.readVaruint(); err != nil || major != 1 {
		return nil, nil, errors.New("ots: unsupported major version")
	}
	if op, err := d.readByte(); err != nil || op != otsSHA256 {
		return nil, nil, errors.New("ots: the file hash op is not sha256")
	}
	digest, err := d.readN(sha256.Size)
	if err != nil {
		return nil, nil, err
	}
	digest = slices.Clone(digest)
	n, err := d.node(digest, 0)
	if err != nil {
		return nil, nil, err
	}
	if d.off != len(data) {
		return nil, nil, fmt.Errorf("ots: %d trailing bytes", len(data)-d.off)
	}
	return digest, n, nil
}

func appendVaruint(out []byte, v uint64) []byte {
	for v >= 0x80 {
		out = append(out, byte(v)|0x80)
		v >>= 7
	}
	return append(out, byte(v))
}

func appendVarbytes(out, b []byte) []byte {
	return append(appendVaruint(out, uint64(len(b))), b...)
}

// serialize writes n as the reference client does: attestations first,
// then operations, each sorted, a 0xff fork marker before every item but
// the last.
func (n *otsNode) serialize(out []byte) []byte {
	attestations := slices.Clone(n.Attestations)
	slices.SortFunc(attestations, func(a, b otsAttestation) int {
		if c := bytes.Compare(a.Tag[:], b.Tag[:]); c != 0 {
			return c
		}
		switch a.Tag {
		case otsTagPending:
			return strings.Compare(a.URI, b.URI)
		case otsTagBitcoin:
			return cmp.Compare(a.Height, b.Height)
		}
		return bytes.Compare(a.Payload, b.Payload)
	})
	edges := slices.Clone(n.Edges)
	slices.SortFunc(edges, func(a, b otsEdge) int {
		if c := cmp.Compare(a.Op.Tag, b.Op.Tag); c != 0 {
			return c
		}
		return bytes.Compare(a.Op.Arg, b.Op.Arg)
	})
	for i, a := range attestations {
		if i < len(attestations)-1 || len(edges) > 0 {
			out = append(out, 0xff)
		}
		out = append(out, 0x00)
		out = append(out, a.Tag[:]...)
		out = appendVarbytes(out, a.Payload)
	}
	for i, e := range edges {
		if i < len(edges)-1 {
			out = append(out, 0xff)
		}
		out = append(out, e.Op.Tag)
		if e.Op.Tag == otsAppend || e.Op.Tag == otsPrepend {
			out = appendVarbytes(out, e.Op.Arg)
		}
		out = e.Next.serialize(out)
	}
	return out
}

// serializeOTSFile writes the detached .ots file of digest and n.
func serializeOTSFile(digest []byte, n *otsNode) []byte {
	out := slices.Clone(otsFileMagic)
	out = appendVaruint(out, 1)
	out = append(out, otsSHA256)
	out = append(out, digest...)
	return n.serialize(out)
}

// otsLeaf is one attestation with the message it attests (nil when
// unknown).
type otsLeaf struct {
	Msg []byte
	Att otsAttestation
}

// leaves returns every attestation of the tree, depth first.
func (n *otsNode) leaves() []otsLeaf {
	var out []otsLeaf
	for _, a := range n.Attestations {
		out = append(out, otsLeaf{Msg: n.Msg, Att: a})
	}
	for _, e := range n.Edges {
		out = append(out, e.Next.leaves()...)
	}
	return out
}
