// Copyright 2020 CUE Authors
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

// Package jsonschema implements the JSON schema standard.
//
// # Mapping and Linking
//
// JSON Schema are often defined in a single file. CUE, on the other hand
// idiomatically defines schema as a definition.
//
// CUE:
//
//	$schema: which schema is used for validation.
//	$id: which validation does this schema provide.
//
//	Foo: _ @jsonschema(sc)
//	@source(https://...) // What schema is used to validate.
//
// NOTE: JSON Schema is a draft standard and may undergo backwards incompatible
// changes.
package jsonschema

import (
	"fmt"
	"net/url"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/mod/semver"
)

// Extract converts JSON Schema data into an equivalent CUE representation.
//
// The generated CUE schema is guaranteed to deem valid any value that is
// a valid instance of the source JSON schema.
//
// The result can be converted to a [cue.Value] via [cue.Context.BuildFile].
// It follows the style of [format.Simplify], so formatting it with that
// option makes no difference.
func Extract(data cue.InstanceOrValue, cfg *Config) (*ast.File, error) {
	return extract(data, cfg, nil)
}

// extract implements [Extract], adding extra to the file's
// declarations before sanitizing it and applying the style.
func extract(data cue.InstanceOrValue, cfg *Config, extra []ast.Decl) (*ast.File, error) {
	cfg = new(*cfg)
	if cfg.MapURL == nil {
		cfg.MapURL = DefaultMapURL
	}
	if cfg.Map == nil {
		cfg.Map = defaultMap
	}
	if cfg.MapRef == nil {
		cfg.MapRef = func(loc SchemaLoc) (string, cue.Path, error) {
			return defaultMapRef(loc, cfg.Map, cfg.MapURL)
		}
	}
	if cfg.DefaultVersion == VersionUnknown {
		cfg.DefaultVersion = DefaultVersion
	}
	if cfg.Strict {
		cfg.StrictKeywords = true
		cfg.StrictFeatures = true
	}
	if cfg.DefaultVersion.is(k8s) {
		cfg.OpenOnlyWhenExplicit = true
	}
	if cfg.ID == "" {
		// Always choose a fully-qualified ID for the schema, even
		// if it doesn't declare one.
		//
		// From https://json-schema.org/draft-07/draft-handrews-json-schema-01#rfc.section.8.1
		// > Informatively, the initial base URI of a schema is the URI at which it was found, or a suitable substitute URI if none is known.
		cfg.ID = DefaultRootID
	}
	rootIDURI, err := url.Parse(cfg.ID)
	if err != nil {
		return nil, fmt.Errorf("invalid Config.ID value %q: %v", cfg.ID, err)
	}
	if !rootIDURI.IsAbs() {
		return nil, fmt.Errorf("Config.ID %q is not absolute URI", cfg.ID)
	}
	targetExp, err := parseTargetLanguageVersion("Config", cfg.TargetLanguageVersion)
	if err != nil {
		return nil, err
	}
	d := &decoder{
		cfg:          cfg,
		targetExp:    targetExp,
		mapURLErrors: make(map[string]bool),
		root:         data.Value(),
		rootID:       rootIDURI,
		defs:         make(map[string]*definedSchema),
		defForValue:  newValueMap[*definedSchema](),
	}

	f := d.decode(d.root)
	if d.errs != nil {
		return nil, d.errs
	}
	f.Decls = append(f.Decls, extra...)
	// Sanitizing may introduce aliases, whose form depends on the version.
	f.SetExperiments(targetExp)
	if err := astutil.SanitizeFiles([]*ast.File{f}); err != nil {
		return nil, fmt.Errorf("cannot sanitize jsonschema resulting syntax: %v", err)
	}
	format.ASTStyle{Labels: true, InlineStructs: true, Ellipsis: true}.Apply(f)
	return f, nil
}

// parseTargetLanguageVersion validates v and returns the experiments enabled
// at that CUE language version. cfgType names the config struct in errors.
func parseTargetLanguageVersion(cfgType, v string) (*cueexperiment.File, error) {
	if v != "" && !semver.IsValid(v) {
		return nil, fmt.Errorf("invalid %s.TargetLanguageVersion value %q: not a semantic version", cfgType, v)
	}
	targetExp, err := cueexperiment.NewFile(v)
	if err != nil {
		return nil, fmt.Errorf("invalid %s.TargetLanguageVersion value %q: %v", cfgType, v, err)
	}
	return targetExp, nil
}

// DefaultVersion defines the default schema version used when
// there is no $schema field and no explicit [Config.DefaultVersion].
const DefaultVersion = VersionDraft2020_12

// A Config configures a JSON Schema encoding or decoding.
type Config struct {
	PkgName string

	// ID sets the URL of the original source, corresponding to the $id field.
	ID string

	// JSON reference of location containing schemas. The empty string indicates
	// that there is a single schema at the root. If this is non-empty,
	// the referred-to location should be an object, and each member
	// is taken to be a schema (by default: see [Config.SingleRoot])
	//
	// Examples:
	//  "#/" or "#"                    top-level fields are schemas.
	//  "#/components/schemas"   the canonical OpenAPI location.
	//
	// Note: #/ should technically _not_ refer to the root of the
	// schema: this behavior is preserved for backwards compatibility
	// only. Just `#` is preferred.
	Root string

	// SingleRoot is consulted only when Root is non-empty.
	// If Root is non-empty and SingleRoot is true, then
	// Root should specify the location of a single schema to extract.
	SingleRoot bool

	// Roots holds a set of JSON references (like [Config.Root]), each
	// identifying the location of a single schema within the JSON Schema data.
	// [Config.MapRef] is called for every schema in this list to determine
	// its location in the generated CUE, so all the schemas can refer to one
	// another. If this field is non-nil, [Config.Root] and [Config.SingleRoot]
	// are ignored. If [Config.AllowNonExistentRoot] is true, no error is given
	// for entries in the list that do not exist.
	//
	// If in doubt, use Root and/or SingleRoot. This functionality
	// is principally here for use by the OpenAPI generator.
	//
	// THIS IS EXPERIMENTAL. API MIGHT CHANGE.
	Roots []string

	// AllowNonExistentRoot prevents an error when there is no value at
	// the above Root path. Such an error can be useful to signal that
	// the data may not be a JSON Schema, but is not always a good idea.
	AllowNonExistentRoot bool

	// Map maps the locations of schemas and definitions to a new location.
	// References are updated accordingly. A returned label must be
	// an identifier or string literal.
	//
	// The default mapping is
	//    {}                     {}
	//    {"definitions", foo}   {#foo} or {#, foo}
	//    {"$defs", foo}         {#foo} or {#, foo}
	//
	// Deprecated: use [Config.MapRef].
	Map func(pos token.Pos, path []string) ([]ast.Label, error)

	// MapURL maps a URL reference as found in $ref to
	// an import path for a CUE package and a path within that package.
	// If this is nil, [DefaultMapURL] will be used.
	//
	// Deprecated: use [Config.MapRef].
	MapURL func(u *url.URL) (importPath string, path cue.Path, err error)

	// NOTE: this method is currently experimental. Its usage and type
	// signature may change.
	//
	// MapRef is used to determine how a JSON schema location maps to
	// CUE. It is used for both explicit references and for named
	// schemas inside $defs and definitions.
	//
	// For example, given this schema:
	//
	// 	{
	// 	    "$schema": "https://json-schema.org/draft/2020-12/schema",
	// 	    "$id": "https://my.schema.org/hello",
	// 	    "$defs": {
	// 	        "foo": {
	// 	            "$id": "https://other.org",
	// 	            "type": "object",
	// 	            "properties": {
	// 	                "a": {
	// 	                    "type": "string"
	// 	                },
	// 	                "b": {
	// 	                    "$ref": "#/properties/a"
	// 	                }
	// 	            }
	// 	        }
	// 	    },
	// 	    "allOf": [{
	// 	        "$ref": "#/$defs/foo"
	// 	    }, {
	// 	        "$ref": "https://my.schema.org/hello#/$defs/foo"
	// 	    }, {
	// 	        "$ref": "https://other.org"
	// 	    }, {
	// 	        "$ref": "https://external.ref"
	//	    }]
	// 	}
	//
	// ... MapRef will be called with the following locations for the
	// $ref keywords in order of appearance (no guarantees are made
	// about the actual order or number of calls to MapRef):
	//
	//	ID                                      RootRel
	//	https://other.org/properties/a          https://my.schema.org/hello#/$defs/foo/properties/a
	//	https://my.schema.org/hello#/$defs/foo  https://my.schema.org/hello#/$defs/foo
	//	https://other.org                       https://my.schema.org/hello#/$defs/foo
	//	https://external.ref                    <nil>
	//
	// It will also be called for the named schema in #/$defs/foo with these arguments:
	//
	//	https://other.org                       https://my.schema.org/hello#/$defs/foo
	//
	// MapRef should return the desired CUE location for the schema with
	// the provided IDs, consisting of the import path of the package
	// containing the schema, and a path within that package. If the
	// returned import path is empty, the path will be interpreted
	// relative to the root of the generated JSON schema.
	//
	// Note that MapRef is general enough to subsume use of [Config.Map] and
	// [Config.MapURL], which are both now deprecated. If all three fields are
	// nil, [DefaultMapRef] will be used.
	MapRef func(loc SchemaLoc) (importPath string, relPath cue.Path, err error)

	// NOTE: this method is currently experimental. Its usage and type
	// signature may change.
	//
	// DefineSchema is called, if not nil, for any schema that is defined
	// within the json schema being converted but is mapped somewhere
	// external via [Config.MapRef]. The invoker of [Extract] is
	// responsible for defining the schema in the correct place as described
	// by the import path and its relative CUE path.
	//
	// The importPath and path are exactly as returned by [Config.MapRef].
	// If this or [Config.MapRef] is nil this function will never be called.
	// Note that importPath will never be empty, because if MapRef
	// returns an empty importPath, it's specifying an internal schema
	// which will be defined accordingly.
	DefineSchema func(importPath string, path cue.Path, e ast.Expr, docComment *ast.CommentGroup)

	// NOTE: this field is currently experimental. Its usage and type
	// signature may change.
	//
	// Base holds an initial skeleton for the extracted output. Fields from
	// the base appear in the resulting file in the order they hold in the
	// base, before any other top-level declarations, and a base field with
	// the placeholder value _ marks a position that an extracted schema can
	// be placed at (via [Config.MapRef]); a placeholder field that no schema
	// is placed at retains the value _.
	//
	// The base must consist only of regular fields (no embeddings, aliases,
	// or constraints such as ? and !) with identifier or simple string
	// labels, holding values composed of struct literals, list literals and
	// other expressions, which are treated as opaque leaf values.
	//
	// THIS IS EXPERIMENTAL. API MIGHT CHANGE.
	Base *ast.File

	// TODO: configurability to make it compatible with OpenAPI, such as
	// - locations of definitions: #/components/schemas, for instance.
	// - selection and definition of formats
	// - documentation hooks.

	// Strict reports an error for unsupported features and keywords,
	// rather than ignoring them. When true, this is equivalent to
	// setting both StrictFeatures and StrictKeywords to true.
	Strict bool

	// StrictFeatures reports an error for features that are known
	// to be unsupported.
	StrictFeatures bool

	// StrictKeywords reports an error when unknown keywords
	// are encountered.
	StrictKeywords bool

	// OpenOnlyWhenExplicit requires a schema to be explicitly opened before a
	// `...` will be added to a struct. A schema is considered
	// explicitly opened when `additionalProperties` is present (unless
	// its value is false) or, when the version is
	// [VersionKubernetesCRD], when
	// `x-kubernetes-preserve-unknown-fields` is set.
	//
	// Set to true when you'd like non-explicitly specified fields
	// to be disallowed by default.
	//
	// This is useful for Kubernetes schemas and CRDs which never
	// use additionalProperties: false but are nonetheless desired
	// to be treated as closed.
	//
	// Implied true when the version is [VersionKubernetesCRD] or
	// [VersionKubernetesAPI].
	OpenOnlyWhenExplicit bool

	// DefaultVersion holds the default schema version to use
	// when no $schema field is present. If it is zero, [DefaultVersion]
	// will be used.
	DefaultVersion Version

	// TargetLanguageVersion holds the CUE language version that the
	// extracted syntax must be valid at. The empty string means the
	// current one; any other must be a valid semantic version, such as
	// "v0.18.0". Note that this is unrelated to [Config.DefaultVersion],
	// which selects a JSON Schema dialect.
	//
	// Set it when writing the result into a module that declares an older
	// language version, as a spelling valid today may not parse there: an
	// alias is written in the postfix form from v0.18.0 on, and in the
	// prefix form before it; a numeric const or enum is written as a ==
	// comparison from v0.15.0 on, and as a pair of bounds before it.
	TargetLanguageVersion string

	_ struct{} // prohibit casting from different type.
}

// SchemaLoc defines the location of schema, both in absolute
// terms as its canonical ID and, optionally, relative to the
// root of the value passed to [Extract].
type SchemaLoc struct {
	// ID holds the canonical URI of the schema, as declared
	// by the schema or one of its parents.
	ID *url.URL

	// IsLocal holds whether the schema has been defined locally.
	// If true, then [SchemaLoc.Path] holds the path from the root
	// value, as passed to [Extract], to the schema definition.
	IsLocal bool
	Path    cue.Path
}

func (loc SchemaLoc) String() string {
	if loc.IsLocal {
		return fmt.Sprintf("id=%v localPath=%v", loc.ID, loc.Path)
	}
	return fmt.Sprintf("id=%v", loc.ID)
}
