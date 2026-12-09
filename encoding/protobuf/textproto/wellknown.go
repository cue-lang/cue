// Copyright 2026 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package textproto

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/encoding/protobuf/pbinternal"

	pbast "github.com/protocolbuffers/txtpbfmt/ast"
)

// Well-known types are those which cue import proto represents by their
// JSON mapping rather than as a message, such as a string for
// google.protobuf.Duration. Textproto has no such mapping, so they are
// converted to and from their messages. Only the type in a @protobuf
// attribute tells such a field apart. A field whose schema is a struct
// spells out the message instead, and is converted like any other.

// wellKnownType reports the name within google.protobuf of the well-known
// type that a field with the given type in its @protobuf attribute holds,
// or "" if it holds any other type.
func wellKnownType(typ string) string {
	if rest, ok := strings.CutPrefix(typ, "map["); ok {
		_, typ, _ = strings.Cut(rest, "]")
	}
	typ = strings.TrimPrefix(strings.TrimSpace(typ), ".")
	name, ok := strings.CutPrefix(typ, "google.protobuf.")
	if !ok {
		return ""
	}
	switch name {
	case "Duration", "Timestamp":
		return name
	}
	return ""
}

// wellKnownField reports the well-known type of a field with the given
// info, like [wellKnownType]. A field whose schema is a struct has none,
// as it spells out the message rather than its JSON mapping.
func wellKnownField(info *pbinternal.Info) string {
	if info.ValueType == pbinternal.Message {
		return ""
	}
	return wellKnownType(info.Type)
}

// The ranges of the seconds of a google.protobuf.Duration and Timestamp.
const (
	maxDurationSeconds  = 315_576_000_000 // about 10000 years
	minTimestampSeconds = -62_135_596_800 // 0001-01-01T00:00:00Z
	maxTimestampSeconds = 253_402_300_799 // 9999-12-31T23:59:59Z
)

// durationString reports the JSON mapping of a google.protobuf.Duration,
// and whether it has one.
func durationString(sec, nanos int64) (string, bool) {
	if sec < -maxDurationSeconds || sec > maxDurationSeconds ||
		nanos <= -1e9 || nanos >= 1e9 ||
		(sec > 0 && nanos < 0) || (sec < 0 && nanos > 0) {
		return "", false
	}
	sign := ""
	if sec < 0 || nanos < 0 {
		sign, sec, nanos = "-", -sec, -nanos
	}
	return fmt.Sprintf("%s%d%ss", sign, sec, fraction(nanos)), true
}

// timestampString reports the JSON mapping of a google.protobuf.Timestamp,
// and whether it has one.
func timestampString(sec, nanos int64) (string, bool) {
	if sec < minTimestampSeconds || sec > maxTimestampSeconds ||
		nanos < 0 || nanos >= 1e9 {
		return "", false
	}
	t := time.Unix(sec, 0).UTC()
	return t.Format("2006-01-02T15:04:05") + fraction(nanos) + "Z", true
}

// fraction formats nanoseconds as the fraction of a second,
// with as few of 0, 3, 6 or 9 digits as hold it.
func fraction(nanos int64) string {
	if nanos == 0 {
		return ""
	}
	s := fmt.Sprintf(".%09d", nanos)
	s = strings.TrimSuffix(s, "000")
	s = strings.TrimSuffix(s, "000")
	return s
}

// decodeWellKnown decodes n, a value of the given well-known type,
// to the JSON mapping of that type.
func (d *decoder) decodeWellKnown(typ string, n *pbast.Node) ast.Expr {
	if len(n.Values) > 0 {
		// The JSON mapping, a string, is decoded too, even though it is
		// not valid textproto.
		return d.decodeScalar(pbinternal.String, n)
	}

	fields := d.singular(typ, n, "seconds", "nanos")
	sec, nanos := d.decodeInt(fields["seconds"]), d.decodeInt(fields["nanos"])
	format := durationString
	if typ == "Timestamp" {
		format = timestampString
	}
	s, ok := format(sec, nanos)
	if !ok {
		d.addErrf(n.Start, "invalid google.protobuf.%s", typ)
	}
	return ast.NewString(s)
}

// singular returns the fields of n by name. It is a message of the given
// well-known type, or one nested in it, whose fields must be among names
// and set once at most.
func (d *decoder) singular(typ string, n *pbast.Node, names ...string) map[string]*pbast.Node {
	fields := map[string]*pbast.Node{}
	for _, c := range n.Children {
		switch {
		case c.IsCommentOnly():
		case !slices.Contains(names, c.Name):
			d.addErrf(c.Start, "unknown field %q in google.protobuf.%s", c.Name, typ)
		case fields[c.Name] != nil:
			d.addErrf(c.Start, "field %q of google.protobuf.%s set more than once", c.Name, typ)
		default:
			fields[c.Name] = c
		}
	}
	return fields
}

// decodeScalar decodes n, a field of a well-known message, as a scalar
// of the given type.
func (d *decoder) decodeScalar(typ pbinternal.ValueType, n *pbast.Node) ast.Expr {
	f := &fieldInfo{Info: pbinternal.Info{Name: n.Name, ValueType: typ}}
	return d.decodeValue(f, n)
}

// decodeInt decodes n, an integer field of a well-known message,
// which is zero if nil.
func (d *decoder) decodeInt(n *pbast.Node) int64 {
	if n == nil {
		return 0
	}
	if len(n.Values) != 1 {
		d.addErrf(n.Start, "expected 1 value, found %d", len(n.Values))
		return 0
	}
	i, err := parseInt(n.Values[0].Value, 64)
	if err != nil {
		d.addErrf(n.Start, "invalid integer %s", n.Values[0].Value)
	}
	return i
}

// parseInt parses an integer of the text format which fits in the given
// number of bits. Unlike a Go literal, it has no plus sign, underscores,
// or 0b and 0o prefixes.
func parseInt(s string, bits int) (int64, error) {
	digits := strings.ToLower(strings.TrimPrefix(s, "-"))
	if strings.ContainsAny(digits, "+_o") || strings.HasPrefix(digits, "0b") {
		return 0, strconv.ErrSyntax
	}
	return strconv.ParseInt(s, 0, bits)
}
