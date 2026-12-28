package stats

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/internal"
)

var zero = Counts{EvalVersion: internal.EvalV3}

func TestStatsArithmetic(t *testing.T) {
	// Minimal smoke test to catch fields we might have
	// added but forgotten to implement arithmetic for.
	s1 := zero
	s2 := randCounts()
	s1.Add(s2)
	qt.Assert(t, qt.Equals(s1, s2))

	diff := withZeroMax(s2.Since(s1))
	qt.Assert(t, qt.Equals(diff, zero))
}

// TestStatsAddZero checks that the zero Counts can be added to and from,
// such as the counts of a task which has not run yet.
func TestStatsAddZero(t *testing.T) {
	s := randCounts()

	sum := Counts{}
	sum.Add(s)
	qt.Assert(t, qt.Equals(sum, s))

	sum.Add(Counts{})
	qt.Assert(t, qt.Equals(sum, s))

	sum = Counts{}
	sum.Add(Counts{})
	qt.Assert(t, qt.Equals(sum, Counts{}))
}

func TestStatsString(t *testing.T) {
	// Smoke test that the string form mentions all the fields.
	s := randCounts().String()
	ct := reflect.TypeFor[Counts]()
	for field := range ct.Fields() {
		name := field.Name
		switch name {
		case "EvalVersion":
			continue
		case "Retained":
			// Special case for Retained for some reason.
			name = "Retain"
		}
		if !strings.Contains(s, name) {
			t.Errorf("string does not mention field %q", name)
		}
	}
}

// randCounts sets all the counts to random values >= 2.
func randCounts() Counts {
	s := new(Counts)
	for f, v := range reflect.ValueOf(s).Elem().Fields() {
		switch p := v.Addr().Interface().(type) {
		case *int64:
			*p = rand.Int64N(1000000) + 2
		case *internal.EvaluatorVersion:
			*p = zero.EvalVersion
		default:
			panic(fmt.Errorf("unexpected type for field %s", f.Name))
		}
	}
	return *s
}

func withZeroMax(c Counts) Counts {
	for f, v := range reflect.ValueOf(&c).Elem().Fields() {
		if strings.HasPrefix(f.Name, "Max") {
			v.SetZero()
		}
	}
	return c
}
