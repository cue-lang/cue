// Copyright 2025 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package adt

import (
	"slices"
	"testing"
)

func TestMergeCloseInfo(t *testing.T) {
	tests := []struct {
		name     string
		nv       *nodeContext
		nw       *nodeContext
		expected *nodeContext
	}{{
		name: "merge with no conflicts",
		nv: &nodeContext{
			nodeTransient: nodeTransient{
				node: &Vertex{
					Arcs: []*Vertex{
						{Label: 1, state: &nodeContext{}},
					},
				},
			},
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 1},
				},
				replaceIDs: []replaceID{
					{from: 1, to: 2},
				},
			},
		},
		nw: &nodeContext{
			nodeTransient: nodeTransient{
				node: &Vertex{
					Arcs: []*Vertex{
						{Label: 1, state: &nodeContext{}},
					},
				},
			},
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 2},
				},
				replaceIDs: []replaceID{
					{from: 2, to: 3},
				},
			},
		},
		expected: &nodeContext{
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 1},
					{id: 2},
				},
				replaceIDs: []replaceID{
					{from: 1, to: 2},
					{from: 2, to: 3},
				},
			},
		},
	}, {
		name: "merge with conflicts",
		nv: &nodeContext{
			nodeTransient: nodeTransient{
				node: &Vertex{
					Arcs: []*Vertex{
						{Label: 1, state: &nodeContext{}},
					},
				},
			},
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 1},
				},
				replaceIDs: []replaceID{
					{from: 1, to: 2},
				},
			},
		},
		nw: &nodeContext{
			nodeTransient: nodeTransient{
				node: &Vertex{
					Arcs: []*Vertex{
						{Label: 2, state: &nodeContext{}},
					},
				},
			},
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 1},
				},
				replaceIDs: []replaceID{
					{from: 1, to: 3},
				},
			},
		},
		expected: &nodeContext{
			nodeBuffers: nodeBuffers{
				conjunctInfo: []conjunctInfo{
					{id: 1},
				},
				replaceIDs: []replaceID{
					{from: 1, to: 2},
					{from: 1, to: 3},
				},
			},
		},
	},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mergeCloseInfo(tt.nv, tt.nw)
			if !slices.Equal(tt.nv.conjunctInfo, tt.expected.conjunctInfo) {
				t.Errorf("conjunctInfo got %v, want %v", tt.nv.conjunctInfo, tt.expected.conjunctInfo)
			}
			if !slices.Equal(tt.nv.replaceIDs, tt.expected.replaceIDs) {
				t.Errorf("replaceIDs got %v, want %v", tt.nv.replaceIDs, tt.expected.replaceIDs)
			}
		})
	}
}

// TestLookupRawState tests which lookups may use the index kept by the state
// of a vertex with many arcs which is not finalized. No value reaches the
// other cases without evaluating such a vertex from two contexts at once.
func TestLookupRawState(t *testing.T) {
	owner, other := &OpContext{}, &OpContext{}
	v := &Vertex{}
	for i := range 2 * arcIndexThreshold {
		f := MakeIntLabel(StringLabel, int64(i))
		v.Arcs = append(v.Arcs, &Vertex{Parent: v, Label: f})
	}
	n := &nodeContext{nodeTransient: nodeTransient{node: v}}
	n.ctx = owner
	v.state = n
	last := v.Arcs[len(v.Arcs)-1]

	// Another context only reads v.
	if got := v.lookupRaw(other, last.Label); got != last {
		t.Errorf("lookup by another context: got %p, want %p", got, last)
	}
	if n.arcIndex != nil {
		t.Errorf("lookup by another context built the index of the state")
	}

	// A copy of v shares its state, whose index is of the arcs of v.
	w := *v
	w.Arcs = v.Arcs[:len(v.Arcs)-1]
	if got := w.lookupRaw(owner, last.Label); got != nil {
		t.Errorf("lookup in a copy found an arc which it does not have")
	}

	// The context which made the state builds and uses its index.
	if got := v.lookupRaw(owner, last.Label); got != last {
		t.Errorf("lookup by the owning context: got %p, want %p", got, last)
	}
	if len(n.arcIndex) != len(v.Arcs) {
		t.Errorf("lookup by the owning context did not build the index")
	}
}
