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

package pbinternal_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/encoding/protobuf/pbinternal"
)

func TestParts(t *testing.T) {
	// A chain of messages which each embed the previous one twice,
	// which is expanded once per message rather than once per path.
	var chain strings.Builder
	const chainLen = 32
	for i := 1; i <= chainLen; i++ {
		fmt.Fprintf(&chain, "#Chain%d: {#Chain%[2]d, #Chain%[2]d}\n", i, i-1)
	}

	ctx := cuecontext.New()
	v := ctx.CompileString(chain.String() + `
		#Chain0: {
			x?: int64
		}
		#Plain: {
			a?: int64
		}
		#Meta: {
			id?: int64
		}
		#DiamondA: {
			#Meta...
			a?: int64
		}
		#DiamondB: {
			#Meta...
			b?: int64
		}
		#Diamond: {
			#DiamondA
			#DiamondB
		}
		#Msg: {
			id?: int64
			{} | {a: int64} | {b: string}
		}
		#Wrapped: {
			#Msg
		}
		#Extended: {
			#Msg...
			c?: int64
		}
		#Outer: {
			#Inner: {
				id?: int64
				{} | {a: int64}
			}
		}
		#NestedWrapped: {
			#Outer.#Inner
		}
		#Self: {
			a?: int64
			#Self...
		}
		#SelfWrapped: {
			#SelfWrapped
		}
		#Both: {
			{} | {
				#Meta...
				a: int64
			} | {
				b: int64
			}
			#Meta...
		}
		#Two: {
			a?: int64
			{} | {b: int64}
		}
		#Two: {
			c?: int64
		}
		#MsgBoth: {
			#Msg...
			{} | {
				#Msg...
				c: int64
			} | {
				d: string
			}
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		path string
		want []string // the kind and fields of each part
	}{
		{"#Plain", nil},
		{"#Diamond", nil},
		{"#Msg", []string{"oneof", "oneof a", "oneof b", "fields id?"}},
		// A struct with a single embedded reference.
		{"#Wrapped", []string{"oneof", "oneof a", "oneof b", "fields id?"}},
		// An embedding which leaves the message open.
		{"#Extended", []string{"oneof", "oneof a", "oneof b", "fields id? c?"}},
		{"#NestedWrapped", []string{"oneof", "oneof a", "fields id?"}},
		// A message embedding itself adds no fields.
		{"#Self", nil},
		{"#SelfWrapped", nil},
		// An embedding shared with a oneof alternative stays a regular part.
		{"#Both", []string{"oneof", "oneof id? a", "oneof b", "fields id?"}},
		// As does a message with oneofs, whose alternatives are listed once.
		{"#MsgBoth", []string{"oneof", "oneof a", "oneof b", "oneof", "oneof c", "oneof d", "fields id?"}},
		// The regular fields of each conjunct of a message are unified.
		{"#Two", []string{"oneof", "oneof b", "fields a? c?"}},
		{fmt.Sprintf("#Chain%d", chainLen), nil},
	}
	for _, tt := range tests {
		var got []string
		add := func(kind string, v cue.Value) {
			if err := v.Err(); err != nil {
				t.Errorf("%s: %v", tt.path, err)
			}
			for iter, _ := v.Fields(cue.Optional(true)); iter.Next(); {
				kind += " " + iter.Selector().String()
			}
			got = append(got, kind)
		}
		alternatives, regular := pbinternal.Parts(v.LookupPath(cue.ParsePath(tt.path)))
		for _, alt := range alternatives {
			add("oneof", alt)
		}
		if regular.Exists() {
			add("fields", regular)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: got parts %q, want %q", tt.path, got, tt.want)
		}
	}
}
