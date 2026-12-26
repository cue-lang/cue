// Copyright 2019 CUE Authors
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

package cuego_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"cuelang.org/go/cuego"
)

type Sum struct {
	A int `cue:"C-B" json:",omitempty"`
	B int `cue:"C-A" json:",omitempty"`
	C int `cue:"A+B & >=5" json:",omitempty"`
}

func checkErr(t *testing.T, got error, want string) {
	t.Helper()
	if (got == nil) != (want == "") {
		t.Errorf("error: got %v; want %v", got, want)
	}
}
func TestValidate(t *testing.T) {
	fail := "some error"
	testCases := []struct {
		name        string
		value       interface{}
		constraints string
		err         string
		// constrainErr is the error expected from Constrain, if any.
		constrainErr string
	}{{
		name:  "Sum",
		value: Sum{A: 1, B: 4, C: 5},
	}, {
		name:  "*Sum",
		value: &Sum{A: 1, B: 4, C: 5},
	}, {
		name:  "*Sum: incorrect sum",
		value: &Sum{A: 1, B: 4, C: 6},
		err:   fail,
	}, {
		name:  "*Sum: field C is too low",
		value: &Sum{A: 1, B: 3, C: 4},
		err:   fail,
	}, {
		name:  "*Sum: nil value",
		value: (*Sum)(nil),
	}, {
		name:        "*Sum: nil disallowed by constraint",
		value:       (*Sum)(nil),
		constraints: "!=null",
		err:         fail,
	}, {
		name:        "*Sum: non-nil value with nil disallowed",
		value:       &Sum{A: 1, B: 4, C: 5},
		constraints: "!=null",
	}, {
		// Not a typical constraint, but it is possible.
		name:        "string list",
		value:       []string{"a", "b", "c"},
		constraints: `[_, "b", ...]`,
	}, {
		name:         "constraints with a syntax error",
		value:        []string{"a"},
		constraints:  `[`,
		constrainErr: fail,
	}, {
		name:         "constraints which fail to compile",
		value:        []string{"a"},
		constraints:  `[...missing]`,
		constrainErr: fail,
	}, {
		name:         "constraints incompatible with the type",
		value:        []string{"a"},
		constraints:  `{}`,
		constrainErr: fail,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c := &cuego.Context{}
			if tc.constraints != "" {
				err := c.Constrain(tc.value, tc.constraints)
				checkErr(t, err, tc.constrainErr)
				if err != nil || tc.constrainErr != "" {
					return
				}
			}
			err := c.Validate(tc.value)
			checkErr(t, err, tc.err)
		})
	}

	// A nil value has no type to validate against, which is an error.
	t.Run("nil", func(t *testing.T) {
		checkErr(t, cuego.Validate(nil), fail)
	})
}

// TestConstrainConcurrent checks that constraints registered while other
// goroutines first use the same type are not lost.
// The race is timing-dependent, so try a number of fresh contexts.
func TestConstrainConcurrent(t *testing.T) {
	for range 200 {
		c := &cuego.Context{}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := c.Validate([]string{"a", "b"}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Go(func() {
			if err := c.Constrain([]string{}, `[_, "b", ...]`); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if err := c.Validate([]string{"a", "c"}); err == nil {
			t.Fatal("constraints are not applied after concurrent use")
		}
	}
}

// TestConstrainConcurrentAll checks that concurrent calls to Constrain
// for the same type all take effect.
func TestConstrainConcurrentAll(t *testing.T) {
	for range 100 {
		c := &cuego.Context{}
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				if err := c.Constrain(map[string]int{}, fmt.Sprintf(`{k%d?: <10}`, i)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for i := range 4 {
			if err := c.Validate(map[string]int{fmt.Sprintf("k%d", i): 20}); err == nil {
				t.Fatalf("constraint %d is not applied", i)
			}
		}
	}
}

// selfValidating validates itself when marshaled, as part of being validated.
type selfValidating struct{ A int }

func (s selfValidating) MarshalJSON() ([]byte, error) {
	type plain selfValidating
	if err := cuego.Validate(plain(s)); err != nil {
		return nil, err
	}
	return json.Marshal(plain(s))
}

// TestValidateReentrant checks that a type can use this package
// as part of its own conversion to CUE.
func TestValidateReentrant(t *testing.T) {
	checkErr(t, cuego.Validate(selfValidating{A: 1}), "")
}

func TestUpdate(t *testing.T) {
	type sump struct {
		A *int `cue:"C-B"`
		B *int `cue:"C-A"`
		C *int `cue:"A+B"`
	}
	one := 1
	two := 2
	fail := "some error"
	_ = fail
	_ = one
	testCases := []struct {
		name        string
		value       interface{}
		result      interface{}
		constraints string
		err         string
	}{{
		name:   "*Sum",
		value:  &Sum{A: 1, B: 4, C: 5},
		result: &Sum{A: 1, B: 4, C: 5},
	}, {
		name:   "*Sum: missing C",
		value:  &Sum{A: 1, B: 4},
		result: &Sum{A: 1, B: 4, C: 5},
	}, {
		name:   "*sump",
		value:  &sump{A: &one, B: &one},
		result: &sump{A: &one, B: &one, C: &two},
	}, {
		name:   "*Sum: backwards",
		value:  &Sum{B: 4, C: 8},
		result: &Sum{A: 4, B: 4, C: 8},
	}, {
		name:   "*Sum: sum too low",
		value:  &Sum{A: 1, B: 3},
		result: &Sum{A: 1, B: 3}, // Value should not be updated
		err:    fail,
	}, {
		name:   "*Sum: sum underspecified",
		value:  &Sum{A: 1},
		result: &Sum{A: 1}, // Value should not be updated
		err:    fail,
	}, {
		name:   "Sum: cannot modify",
		value:  Sum{A: 3, B: 4, C: 7},
		result: Sum{A: 3, B: 4, C: 7},
		err:    fail,
	}, {
		name:   "*Sum: cannot update nil value",
		value:  (*Sum)(nil),
		result: (*Sum)(nil),
		err:    fail,
	}, {
		name:   "cannot modify slice",
		value:  []string{"a", "b", "c"},
		result: []string{"a", "b", "c"},
		err:    fail,
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c := &cuego.Context{}
			if tc.constraints != "" {
				err := c.Constrain(tc.value, tc.constraints)
				if err != nil {
					t.Fatal(err)
				}
			}
			err := c.Complete(tc.value)
			checkErr(t, err, tc.err)
			if !reflect.DeepEqual(tc.value, tc.result) {
				t.Errorf("value:\n got: %#v;\nwant: %#v", tc.value, tc.result)
			}
		})
	}
}
