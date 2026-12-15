// Copyright 2023 CUE Authors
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

// Package openapi provides OpenAPI encoding and decoding functionality.
//
// This is an EXPERIMENTAL API.
//
//cue:pure
package openapi

import (
	"cuelang.org/go/cue"
	"cuelang.org/go/encoding/openapi"
	"cuelang.org/go/internal/core/adt"
	internaljson "cuelang.org/go/internal/encoding/json"
	"cuelang.org/go/internal/pkg"
	"cuelang.org/go/internal/value"
)

var (
	expandReferencesPath = cue.MakePath(cue.Str("expandReferences"))
	infoPath             = cue.MakePath(cue.Str("info"))
)

// MarshalSchema returns the OpenAPI encoding of schema.
// The config value selects the OpenAPI version and further adjustments.
//
// Experimental: this API may change.
//
// config can have the following fields:
//
//	#Config: {
//	  // version holds the OpenAPI version to use when marshaling.
//	  // Currently only "3.0.0" is supported.
//	  version!: "3.0.0" // currently "3.0.0" only
//
//	  // selfContained has no effect; all non-expanded external
//	  // references are always included.
//	  selfContained?: bool
//
//	  // expandReferences replaces references with actual objects when generating
//	  // OpenAPI Schema. It is an error for a CUE value to refer to itself
//	  // if this option is used.
//	  expandReferences?: bool
//
//	  // info specifies the info section of the OpenAPI document.
//	  info?: {
//	    title!:          string
//	    version!:        string
//	    summary?:        string
//	    description?:    string
//	    termsOfService?: string
//	    contact?:        #Contact
//	    license?:        #License
//	  }
//	}
func MarshalSchema(config cue.Value, schema pkg.Schema) (string, error) {
	// TODO: implement a proper struct for schema.

	ctx := value.OpContext(schema)
	return marshalSchema(ctx, config, schema)
}

func marshalSchema(_ *adt.OpContext, config cue.Value, schema pkg.Schema) (string, error) {
	expandReferences, _ := config.LookupPath(expandReferencesPath).Bool()

	version, err := config.LookupPath(cue.ParsePath("version")).String()
	if err != nil {
		return "", err
	}

	c := &openapi.Config{
		Version:          version,
		ExpandReferences: expandReferences,
	}

	if info := config.LookupPath(infoPath); info.Exists() {
		c.Info = info
	}

	f, err := openapi.Generate(schema, c)
	if err != nil {
		return "", err
	}
	v := value.Context(schema).BuildFile(f)
	if err := v.Err(); err != nil {
		return "", err
	}
	b, err := internaljson.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
