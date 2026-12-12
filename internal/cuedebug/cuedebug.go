package cuedebug

import (
	"fmt"
	"os"
	"sync"
)

// Flags holds the set of global CUE_DEBUG flags. It is initialized by Init.
var Flags Config

// Config holds the set of known CUE_DEBUG flags.
//
// The field doc comments below are the source of truth for the CUE_DEBUG
// section of `cue help environment`; run
// "go generate cuelang.org/go/cmd/cue/cmd" after changing them.
type Config struct {
	// HTTP enables JSON logging per HTTP request and response made
	// when interacting with module registries.
	HTTP bool

	// TODO: consider moving these evaluator-related options into a separate
	// struct, so that it can be used in an API. We should use embedding,
	// or some other mechanism, in that case to allow for the full set of
	// allowed environment variables to be known.

	// Strict sets whether extra aggressive checking should be done.
	Strict bool

	// LogEval sets the log level for the evaluator.
	// There are currently only two levels:
	//
	//	0: no logging
	//	1: logging
	LogEval int8

	// Sharing enables structure sharing.
	Sharing bool `cuedebug:"default:true"`

	// SortFields forces fields in a struct to be sorted
	// lexicographically.
	SortFields bool

	// OpenDef disables the check for closedness of definitions.
	OpenDef bool

	// ToolsFlow causes [cuelang.org/go/tools/flow] to print a task dependency mermaid graph.
	ToolsFlow bool

	// ParserTrace causes [cuelang.org/go/cue/parser] to print a trace of parsed productions.
	ParserTrace bool
}

// Init initializes Flags. Note: this isn't named "init" because we
// don't always want it to be called (for example we don't want it to be
// called when running "cue help"), and also because we want the failure
// mode to be one of error not panic, which would be the only option if
// it was a top level init function.
//
// TODO: only the cue command reports the error; Go API users such as
// [cuelang.org/go/cue/cuecontext.New] and [cuelang.org/go/cue/format] ignore it.
func Init() error {
	// Read CUE_DEBUG on every call so go test records it as a cache input;
	// see the matching note in internal/cueexperiment.
	os.Getenv("CUE_DEBUG")
	return initOnce()
}

var initOnce = sync.OnceValue(func() error {
	var err error
	Flags, err = Parse(os.Getenv("CUE_DEBUG"))
	if err != nil {
		return fmt.Errorf("error in CUE_DEBUG: %w", err)
	}
	return nil
})
