// Copyright 2018 CUE Authors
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

package cmd

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"golang.org/x/text/language"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/cuedebug"
	"cuelang.org/go/internal/encoding"
	"cuelang.org/go/internal/filetypes"
	"cuelang.org/go/internal/value"
)

func defaultConfig() (*config, error) {
	return &config{
		loadCfg: &load.Config{
			ParseFile: func(name string, src interface{}, cfg parser.Config) (*ast.File, error) {
				cuedebug.Init()
				if cuedebug.Flags.ParserTrace {
					cfg = cfg.Apply(parser.Trace)
				}
				return parser.ParseFile(name, src, cfg)
			},
			Registry: getLazyRegistry(), // delay any setup errors until we actually need the registry
		},
	}, nil
}

func getLang() language.Tag {
	loc := cmp.Or(os.Getenv("LC_ALL"), os.Getenv("LANG"))
	loc, _, _ = strings.Cut(loc, ".")
	return language.Make(loc)
}

// beforeLoad runs every [Extension.BeforeLoad] hook. A command must call it,
// directly or through [loadInstances], before it loads instances which it
// goes on to evaluate. A command which only reads or rewrites their syntax
// calls [load.Instances] directly.
func (c *Command) beforeLoad() error {
	for _, ext := range c.extensions {
		if ext.BeforeLoad == nil {
			continue
		}
		if err := ext.BeforeLoad(c); err != nil {
			return &beforeLoadError{err}
		}
	}
	return nil
}

// beforeLoadError marks an error as that of an [Extension.BeforeLoad] hook.
type beforeLoadError struct{ err error }

func (e *beforeLoadError) Error() string { return e.err.Error() }
func (e *beforeLoadError) Unwrap() error { return e.err }

// loadInstances is [load.Instances] for a command, running
// [Command.beforeLoad] first. The error is that of the hooks alone, as load
// errors are reported on the instances themselves.
func loadInstances(cmd *Command, args []string, cfg *load.Config) ([]*build.Instance, error) {
	if err := cmd.beforeLoad(); err != nil {
		return nil, err
	}
	return load.Instances(args, cfg), nil
}

func loadFromArgs(cmd *Command, args []string, cfg *load.Config) ([]*build.Instance, error) {
	binst, err := loadInstances(cmd, args, cfg)
	if err != nil {
		return nil, err
	}
	if len(binst) == 0 {
		return nil, nil
	}

	return binst, nil
}

// A buildPlan defines what should be done based on command line
// arguments and flags.
//
// TODO: allow --merge/-m to mix in other packages.
type buildPlan struct {
	cmd   *Command
	insts []*build.Instance

	// instance is a pre-compiled instance, which exists if value files are
	// being processed, which may require a schema to decode.
	instance *instance

	cfg *config

	// If orphanFiles are mixed with CUE files and/or if placement flags are used,
	// the instance is also included in insts.
	importing      bool
	mergeData      bool // merge individual data files.
	orphaned       []*decoderInfo
	orphanInstance *build.Instance
	// imported files are files that were orphaned in the build instance, but
	// were placed in the instance by using one of the --files, --list or --path
	// flags.
	imported []*ast.File

	expressions []ast.Expr // only evaluate these expressions within results
	schemaExprs []ast.Expr // select schemas in instance for orphaned values

	// orphan placement flags.
	perFile    bool
	useList    bool
	path       []ast.Label
	useContext bool

	// outFile defines the file to output to. Default is CUE stdout.
	outFile *build.File

	encConfig *encoding.Config

	// importVersions caches the language versions of output modules, and
	// importDirs the output directories with their symlinks evaluated.
	importVersions moduleVersions
	importDirs     map[string]string
}

// instances iterates either over a list of instances, or a list of
// data files. In the latter case, there must be either 0 or 1 other
// instance, with which the data instance may be merged.
func (b *buildPlan) instances() iterator {
	var i iterator
	switch {
	case len(b.orphaned) > 0:
		i = newStreamingIterator(b)
	case len(b.insts) > 0:
		insts, err := buildInstances(b.cmd, b.insts)
		i = &instanceIterator{
			inst: b.instance,
			a:    insts,
			e:    err,
			i:    -1,
		}
	case b.instance != nil:
		i = &instanceIterator{
			a: []*instance{b.instance},
			i: -1,
		}
		b.instance = nil
	default:
		// No instances; return an iterator with zero values.
		// This can happen when the input is an empty jsonl file, for example.
		// Zero iteration may not make much sense in some scenarios like export,
		// but an empty jsonl file is valid, so doing nothing seems reasonable.
		i = &instanceIterator{}
	}
	if len(b.expressions) > 0 {
		return &expressionIter{
			iter: i,
			expr: b.expressions,
			i:    len(b.expressions),
		}
	}
	return i
}

type iterator interface {
	scan() bool
	// value may hold errors, such as a data value which conflicts with
	// the schema; scan does not stop at them, so that each command decides
	// whether to report them and continue, or to stop.
	value() cue.Value
	file() *ast.File // may return nil
	err() error
	close()
	id() string // may return ""
}

type instance struct {
	id  string
	val cue.Value
}

func (i *instance) Value() cue.Value { return i.val }

type instanceIterator struct {
	inst *instance
	a    []*instance
	i    int
	e    error
}

func (i *instanceIterator) scan() bool {
	i.i++
	return i.i < len(i.a) && i.e == nil
}

func (i *instanceIterator) close()     {}
func (i *instanceIterator) err() error { return i.e }
func (i *instanceIterator) value() cue.Value {
	v := i.a[i.i].Value()
	if i.inst != nil {
		v = v.Unify(i.inst.Value())
	}
	return v
}
func (i *instanceIterator) file() *ast.File { return nil }
func (i *instanceIterator) id() string {
	if i.i > len(i.a) {
		return ""
	}
	return i.a[i.i].id
}

type streamingIterator struct {
	b   *buildPlan
	cfg *encoding.Config
	a   []*decoderInfo
	dec *encoding.Decoder
	v   cue.Value
	f   *ast.File
	e   error
}

func newStreamingIterator(b *buildPlan) *streamingIterator {
	i := &streamingIterator{
		cfg: b.encConfig,
		a:   b.orphaned,
		b:   b,
	}
	return i
}

func (i *streamingIterator) file() *ast.File  { return i.f }
func (i *streamingIterator) value() cue.Value { return i.v }
func (i *streamingIterator) id() string       { return "" }

func (i *streamingIterator) scan() bool {
	if i.e != nil {
		return false
	}

	// advance to next value
	if i.dec != nil && !i.dec.Done() {
		i.dec.Next()
		if i.e = i.dec.Err(); i.e != nil {
			return false
		}
	}

	// advance to next stream if necessary
	for i.dec == nil || i.dec.Done() {
		if i.dec != nil {
			i.dec.Close()
			i.dec = nil
		}
		if len(i.a) == 0 {
			return false
		}

		i.dec = i.a[0].dec(i.b)
		if i.e = i.dec.Err(); i.e != nil {
			return false
		}
		i.a = i.a[1:]
	}

	// compose value
	if v, ok := i.dec.DecodedValue(); ok {
		// Keep value-plane documents on the value plane. Rebuilding File()
		// would lose information that syntax cannot represent, such as
		// structure sharing and original conjuncts. Semantic errors are left
		// in the value for the requested operation to handle; formats such as
		// CUE wire can intentionally carry bottom values.
		i.v = v
		i.f = nil
	} else {
		i.f = i.dec.File()
		v := i.b.cmd.ctx.BuildFile(i.dec.EvalFile())
		if err := v.Err(); err != nil {
			i.e = err
			return false
		}
		i.v = v
	}
	if schema := i.b.encConfig.Schema; schema.Exists() {
		// Errors from the schema are left in the value, as above.
		i.v = i.v.Unify(schema) // TODO(required fields): don't merge in schema
		i.f = nil
	}
	return true
}

func (i *streamingIterator) close() {
	if i.dec != nil {
		i.dec.Close()
		i.dec = nil
	}
}

func (i *streamingIterator) err() error {
	if i.dec != nil {
		if err := i.dec.Err(); err != nil {
			return err
		}
	}
	return i.e
}

type expressionIter struct {
	iter iterator
	expr []ast.Expr
	i    int
}

func (i *expressionIter) err() error { return i.iter.err() }
func (i *expressionIter) close()     { i.iter.close() }
func (i *expressionIter) id() string { return i.iter.id() }

func (i *expressionIter) scan() bool {
	i.i++
	if i.i < len(i.expr) {
		return true
	}
	if !i.iter.scan() {
		return false
	}
	i.i = 0
	return true
}

func (i *expressionIter) file() *ast.File { return nil }

func (i *expressionIter) value() cue.Value {
	if len(i.expr) == 0 {
		return i.iter.value()
	}
	v := i.iter.value()
	return value.Context(v).BuildExpr(i.expr[i.i],
		cue.Scope(v),
		cue.InferBuiltins(true),
		cue.ImportPath(i.iter.id()),
	)
}

type config struct {
	mode filetypes.Mode

	fileFilter     string
	reFile         *regexp.Regexp
	encoding       build.Encoding // set if the import mode names a format
	interpretation build.Interpretation

	overrideDefault bool // cue import was given both a mode and --ext

	noMerge bool // do not merge individual data files.

	loadCfg *load.Config
}

func newBuildPlan(cmd *Command, cfg *config) (p *buildPlan, err error) {
	var defCfg *config
	if cfg == nil || cfg.loadCfg == nil {
		var err error
		defCfg, err = defaultConfig()
		if err != nil {
			return nil, err
		}
	}
	if cfg == nil {
		cfg = defCfg
	}
	if cfg.loadCfg == nil {
		cfg.loadCfg = defCfg.loadCfg
	}
	cfg.loadCfg.Stdin = cmd.InOrStdin()
	if cfg.loadCfg.LanguageVersion, err = languageVersionFlag(cmd.Flags()); err != nil {
		return nil, err
	}

	p = &buildPlan{
		cfg:       cfg,
		cmd:       cmd,
		importing: cfg.loadCfg.DataFiles,
	}

	if err := p.parseFlags(); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(p.cfg.fileFilter)
	if err != nil {
		return nil, err
	}
	cfg.reFile = re

	setTags(cfg.loadCfg, cmd.Flags())

	return p, nil
}

func (p *buildPlan) matchFile(file string) bool {
	return p.cfg.reFile.MatchString(file)
}

// writeFileIfChanged behaves like [os.WriteFile] but skips the write when the
// new bytes match the previously-read bytes from the same file. This preserves
// the file's modification time for in-place rewriters that run as a no-op, so
// tools and build systems that key off mtime are not disturbed unnecessarily.
func writeFileIfChanged(filename string, oldData, newData []byte, perm os.FileMode) error {
	if bytes.Equal(oldData, newData) {
		return nil
	}
	return os.WriteFile(filename, newData, perm)
}

func setTags(cfg *load.Config, flags *pflag.FlagSet) {
	tags, _ := flags.GetStringArray(string(flagInject))
	cfg.Tags = append(cfg.Tags, tags...)
	if b, _ := flags.GetBool(string(flagInjectVars)); b {
		cfg.TagVars = load.DefaultTagVars()
	}
}

type decoderInfo struct {
	file *build.File
	d    *encoding.Decoder // may be nil if delayed
}

func (d *decoderInfo) dec(b *buildPlan) *encoding.Decoder {
	if d.d == nil {
		d.d = encoding.NewDecoder(b.cmd.ctx, d.file, b.decoderConfig(d.file))
	}
	return d.d
}

// decoderConfig returns the encoding configuration for f. When importing,
// it targets the version of f's output, if known: only writing the output
// needs it, so [handleFile] reports why it is not.
func (p *buildPlan) decoderConfig(f *build.File) *encoding.Config {
	c := *p.encConfig
	if p.importing {
		if version, err := p.importTarget(cmp.Or(flagOutFile.String(p.cmd), newName(f.Filename, 0))); err == nil {
			c.TargetLanguageVersion = version
		}
	}
	return &c
}

// hasQualifier reports whether the type of f is not what its extension implies.
func hasQualifier(f *build.File) bool {
	implied, err := filetypes.ParseFileAndType(f.Filename, "", filetypes.Input)
	if err != nil {
		implied = &build.File{} // an unknown extension
	}
	return f.Encoding != implied.Encoding ||
		f.Interpretation != implied.Interpretation ||
		f.Form != implied.Form
}

// applyMode applies the mode of cue import to f, a file without a qualifier.
func (c *config) applyMode(f *build.File) {
	if c.overrideDefault {
		if c.encoding != "" {
			f.Encoding = c.encoding
		} else if f.Encoding == "" || f.Encoding == build.Text {
			f.Encoding = build.YAML
		}
		f.Interpretation = c.interpretation
	} else if c.encoding == "" && c.interpretation == "" && f.Interpretation == build.Auto {
		f.Interpretation = "" // the data mode; any others only select files
	}
}

// getDecoders takes the orphaned files of the given instance and splits them in
// schemas and values, saving the build.File and encoding.Decoder in the
// returned slices. It is up to the caller to Close any of the decoders that are
// returned.
func (p *buildPlan) getDecoders(b *build.Instance) (schemas, values []*decoderInfo, err error) {
	files := b.OrphanedFiles
	if p.cfg.overrideDefault {
		files = append(files, b.UnknownFiles...)
	}
	for _, f := range files {
		if !b.User && !p.matchFile(f.Filename) {
			continue
		}
		if p.importing && !hasQualifier(f) {
			p.cfg.applyMode(f)
		}
		switch f.Encoding {
		case build.Protobuf, build.YAML, build.TOML, build.XML, build.JSON, build.JSONL,
			build.Text, build.Binary, build.INI:
		case build.TextProto:
			if p.importing {
				return schemas, values, errors.Newf(token.NoPos,
					"cannot import textproto files")
			}
			// Needs to be decoded after any schema.
			values = append(values, &decoderInfo{f, nil})
			continue
		default:
			// Dynamically registered encodings decode like the generic
			// data encodings above; unregistered ones keep the error.
			if _, ok := filetypes.LookupCodec(string(f.Encoding)); !ok {
				return schemas, values, errors.Newf(token.NoPos,
					"unsupported encoding %q", f.Encoding)
			}
		}
		// Interpretations that need a schema delay creating the decoder
		// so that it sees p.encConfig once the schema has been
		// determined. This applies uniformly to built-in and registered
		// encodings, and is the single place to extend when further
		// schema-requiring interpretations are added.
		if f.Interpretation == build.ProtobufJSON {
			values = append(values, &decoderInfo{f, nil})
			continue
		}

		// We add the module root to the path if there is a module defined.
		c := p.decoderConfig(f)
		if b.Module != "" {
			c.ProtoPath = append(c.ProtoPath, b.Root)
		}
		d := encoding.NewDecoder(p.cmd.ctx, f, c)

		fi, err := filetypes.FromFile(f, p.cfg.mode)
		if err != nil {
			return schemas, values, err
		}
		switch {
		// case !fi.Schema: // TODO: value/schema/auto
		// 	values = append(values, d)
		case fi.Form != build.Schema && fi.Form != build.Final:
			values = append(values, &decoderInfo{f, d})

		case f.Interpretation != build.Auto:
			schemas = append(schemas, &decoderInfo{f, d})

		case d.Interpretation() == "":
			values = append(values, &decoderInfo{f, d})

		default:
			schemas = append(schemas, &decoderInfo{f, d})
		}
	}
	return schemas, values, nil
}

// importFiles imports orphan files for existing instances. Note that during
// import, both schemas and non-schemas are placed (TODO: should we allow schema
// mode here as well? It seems that the existing package should have enough
// typing to allow for schemas).
//
// It is a separate call to allow closing decoders between processing each
// package.
func (p *buildPlan) importFiles(b *build.Instance) error {
	// TODO: assume textproto is imported at top-level or just ignore them.

	schemas, values, err := p.getDecoders(b)
	if err != nil {
		return err
	}
	return p.placeOrphans(b, append(schemas, values...))
}

// parseExprFlags parses the flags holding CUE expressions at the language
// version of the module the loaded instances belong to, so that the same
// language experiments apply to them as to the module's own files; outside a
// module, the current version applies.
func (b *buildPlan) parseExprFlags() error {
	version := parser.Version(b.encConfig.TargetLanguageVersion)
	if b.cfg.mode != filetypes.Input {
		for _, e := range flagExpression.StringArray(b.cmd) {
			expr, err := parser.ParseExpr("--expression", e, version)
			if err != nil {
				return err
			}
			b.expressions = append(b.expressions, expr)
		}
	}
	for _, s := range flagSchema.StringArray(b.cmd) {
		expr, err := parser.ParseExpr("--schema", s, version)
		if err != nil {
			return err
		}
		b.schemaExprs = append(b.schemaExprs, expr)
	}
	return nil
}

func parseArgs(cmd *Command, args []string, cfg *config) (p *buildPlan, err error) {
	p, err = newBuildPlan(cmd, cfg)
	if err != nil {
		return nil, err
	}

	builds, err := loadFromArgs(cmd, args, cfg.loadCfg)
	if err != nil {
		return nil, err
	}
	if builds == nil {
		return nil, errors.Newf(token.NoPos, "invalid args")
	}

	// Report load errors first: a failed load has no target language version,
	// so an error parsing the flags below at the current one would mask them.
	for _, b := range builds {
		if b.Err != nil {
			return nil, suggestModCommand(b.Err)
		}
		// CUE generated from another encoding targets the version of the load;
		// cue import refines it per output with [buildPlan.importTarget].
		p.encConfig.TargetLanguageVersion = cmp.Or(p.encConfig.TargetLanguageVersion, b.TargetLanguageVersion())
	}

	if err := p.parseExprFlags(); err != nil {
		return nil, err
	}
	if err := p.parsePlacementFlags(); err != nil {
		return nil, err
	}

	for _, b := range builds {
		switch {
		case !b.User:
			if p.importing {
				if err := p.importFiles(b); err != nil {
					return nil, err
				}
			}
			p.insts = append(p.insts, b)

		case p.orphanInstance != nil:
			return nil, errors.Newf(token.NoPos,
				"builds contain two file packages")

		default:
			p.orphanInstance = b
		}
	}

	if p.importing && len(p.insts) == 0 && flagGlob.String(p.cmd) != "" {
		return nil, errors.Newf(token.NoPos,
			"use of -n/--name flag without a directory")
	}

	if b := p.orphanInstance; b != nil {
		schemas, values, err := p.getDecoders(b)
		if err != nil {
			return nil, err
		}

		if values == nil {
			values, schemas = schemas, values
		}

		if len(p.insts) > 1 && len(p.schemaExprs) > 0 {
			return nil, errors.Newf(token.NoPos,
				"cannot use --schema/-d with flag more than one schema")
		}

		// Determine the schema: the single loaded package if one is present, or
		// else the orphan instance b. The decoded schema files are then added to
		// it, so that the package and the schema files together form the schema.
		var schema *build.Instance
		switch n := len(p.insts); n {
		default:
			return nil, errors.Newf(token.NoPos,
				"too many packages defined (%d) in combination with files", n)
		case 1:
			schema = p.insts[0]
			p.insts = nil

		case 0:
			bb := *b
			schema = &bb
			b.BuildFiles = nil
			b.Files = nil
		}

		for _, di := range schemas {
			d := di.dec(p)
			for ; !d.Done(); d.Next() {
				if err := schema.AddSyntax(d.File()); err != nil {
					return nil, err
				}
			}
			if err := d.Err(); err != nil {
				return nil, err
			}
			d.Close()
		}

		if schema != nil && len(schema.Files) > 0 {
			insts, err := buildInstances(p.cmd, []*build.Instance{schema})
			if err != nil {
				return nil, err
			}
			inst := insts[0]
			p.instance = inst
			p.encConfig.Schema = inst.Value()
			// Each -d/--schema expression selects a schema within the
			// instance; data must validate against all of them, so unify
			// them into a single schema value.
			for i, expr := range p.schemaExprs {
				v := cmd.ctx.BuildExpr(expr,
					cue.InferBuiltins(true),
					cue.Scope(inst.Value()),
					// Use the schema package's import path so that references
					// to hidden fields, which are qualified by package, resolve
					// against the schema's scope.
					cue.ImportPath(inst.id))
				// Note that we don't check v.Err as we don't care about
				// incomplete errors.
				if err := v.Validate(); err != nil {
					return nil, err
				}
				if i == 0 {
					p.encConfig.Schema = v
				} else {
					p.encConfig.Schema = p.encConfig.Schema.Unify(v)
				}
			}
		} else if len(p.schemaExprs) > 0 {
			return nil, errors.Newf(token.NoPos,
				"-d/--schema flag specified without a schema")
		}

		if len(p.schemaExprs) > 0 && len(values) == 0 {
			return nil, errors.Newf(token.NoPos,
				"-d/--schema flag requires non-CUE input files")
		}

		switch {
		default:
			fallthrough

		case len(p.schemaExprs) > 0:
			p.orphaned = values

		case p.mergeData, p.usePlacement(), p.importing:
			if err = p.placeOrphans(b, values); err != nil {
				return nil, err
			}

		}

		if len(b.Files) > 0 {
			p.insts = append(p.insts, b)
		}
	}

	if len(p.expressions) > 1 {
		p.encConfig.Stream = true
	}
	return p, nil
}

func (b *buildPlan) parseFlags() (err error) {
	b.mergeData = !b.cfg.noMerge && flagMerge.Bool(b.cmd)

	b.encConfig = &encoding.Config{
		Mode:      b.cfg.mode,
		Stdin:     b.cmd.InOrStdin(),
		Stdout:    b.cmd.OutOrStdout(),
		ProtoPath: flagProtoPath.StringArray(b.cmd),
		AllErrors: flagAllErrors.Bool(b.cmd),
		PkgName:   flagPackage.String(b.cmd),
	}

	// For commands with an output mode, like `cue export` or `cue def`.
	if b.cfg.mode != filetypes.Input {
		out := flagOut.String(b.cmd)
		outFile := flagOutFile.String(b.cmd)

		if strings.Contains(out, ":") && strings.Contains(outFile, ":") {
			return errors.Newf(token.NoPos,
				"cannot specify qualifier in both --out and --outfile")
		}
		if outFile == "" {
			outFile = "-"
		}
		if out != "" {
			outFile = out + ":" + outFile
		}
		b.outFile, err = filetypes.ParseFile(outFile, b.cfg.mode)
		if err != nil {
			return err
		}
		b.encConfig.Force = flagForce.Bool(b.cmd)
	}

	// These flags exist only in specific output modes.
	switch b.cfg.mode {
	case filetypes.Export:
		b.encConfig.EscapeHTML = flagEscape.Bool(b.cmd)
	case filetypes.Def:
		b.encConfig.InlineImports = flagInlineImports.Bool(b.cmd)
	}
	return nil
}

// buildInstances builds the given instances without validating them,
// leaving it up to the callers to check their values for errors.
func buildInstances(cmd *Command, binst []*build.Instance) ([]*instance, error) {
	// TODO:
	// If there are no files and User is true, then use those?
	// Always use all files in user mode?
	instances, err := cmd.ctx.BuildInstances(binst)
	if err != nil {
		return nil, err
	}

	insts := make([]*instance, len(instances))
	for i, v := range instances {
		insts[i] = &instance{
			id:  binst[i].ID(),
			val: v,
		}
	}
	return insts, nil
}

// buildToolInstances and buildTools still use the deprecated [cue.Instance]
// API, as [cue.Merge] and [cue.Instance.Build] have no exact replacement:
// Merge keeps only the regular fields of each package, and Build compiles the
// tool files in the scope of the package and unifies them with its files.
func buildToolInstances(cmd *Command, binst []*build.Instance) ([]*cue.Instance, error) {
	// Note that cmd.ctx is nil for help text such as `cue help cmd`.
	// It is left that way, as [mergeToolData] relies on it.
	ctx := cmd.ctx
	if ctx == nil {
		var err error
		if ctx, err = cmd.newContext(); err != nil {
			return nil, err
		}
	}
	r := (*cue.Runtime)(ctx)                //lint:ignore SA1019 see above
	instances, _ := r.BuildInstances(binst) //lint:ignore SA1019 see above
	for _, inst := range instances {
		if inst.Err != nil {
			return nil, inst.Err
		}
	}

	// TODO check errors after the fact in case of ignore.
	for _, inst := range instances {
		if err := inst.Value().Validate(); err != nil {
			return nil, err
		}
	}
	return instances, nil
}

// mergeToolData unifies the data files named on the command line, such as JSON
// or YAML files, with the package they are given alongside, just like commands
// such as `cue export` do. The orphan instance which held the data files is
// dropped once its data has been placed.
func mergeToolData(cmd *Command, binst []*build.Instance) ([]*build.Instance, error) {
	// load.Instances gathers the files named on the command line in a single
	// instance, always last. cmd.ctx is nil for `cue help cmd`, which needs no data.
	orphan := binst[len(binst)-1]
	if !orphan.User || len(orphan.OrphanedFiles) == 0 || cmd.ctx == nil {
		return binst, nil
	}
	if len(binst) > 2 {
		return nil, errors.Newf(token.NoPos,
			"too many packages defined (%d) in combination with files", len(binst)-1)
	}
	target := binst[0] // the loaded package, if any; otherwise the orphan itself
	if len(binst) == 2 && len(orphan.Files) == 0 {
		binst = binst[:1] // the orphan held nothing but the data files
	}

	p := &buildPlan{
		cmd: cmd,
		cfg: &config{
			// A non-user instance like the loaded package has its incoming
			// files filtered by name; the data files were named explicitly on
			// the command line, so an empty pattern lets all of them through.
			reFile: regexp.MustCompile(""),
		},
		encConfig: &encoding.Config{
			Stdin:     cmd.InOrStdin(),
			AllErrors: flagAllErrors.Bool(cmd),
		},
	}
	schemas, values, err := p.getDecoders(orphan)
	if err != nil {
		return nil, err
	}
	// Interpretations such as textproto need a schema to decode against.
	// Build a copy, as target is built again later without the tool files.
	if slices.ContainsFunc(values, func(di *decoderInfo) bool { return di.d == nil }) {
		schema := *target
		p.encConfig.Schema = cmd.ctx.BuildInstance(&schema)
	}
	return binst, p.placeOrphans(target, append(schemas, values...))
}

func buildTools(cmd *Command, args []string) (*cue.Instance, error) {
	binst, err := loadTools(cmd, args)
	if err != nil {
		return nil, err
	}
	return buildLoadedTools(cmd, binst)
}

// loadTools loads the packages in args along with their tool files.
// Errors in the packages themselves are left for [buildLoadedTools].
func loadTools(cmd *Command, args []string) ([]*build.Instance, error) {
	cfg, err := defaultConfig()
	if err != nil {
		return nil, err
	}
	loadCfg := *cfg.loadCfg
	loadCfg.Tools = true
	setTags(&loadCfg, cmd.cmdCmd.Flags())
	if loadCfg.LanguageVersion, err = languageVersionFlag(cmd.cmdCmd.Flags()); err != nil {
		return nil, err
	}

	binst, err := loadFromArgs(cmd, args, &loadCfg)
	if err != nil {
		return nil, err
	}
	if len(binst) == 0 {
		return nil, nil
	}
	return mergeToolData(cmd, binst)
}

// buildLoadedTools builds the packages from [loadTools] into a single
// instance holding their tool files.
func buildLoadedTools(cmd *Command, binst []*build.Instance) (*cue.Instance, error) {
	if len(binst) == 0 {
		return nil, nil
	}
	included := map[string]bool{}

	ti := binst[0].Context().NewInstance(binst[0].Root, nil)
	// For @embed to also work in _tool.cue files, we must pass the module info along.
	ti.Module = binst[0].Module
	ti.Root = binst[0].Root
	// Resolve imports the same way as the package the tool files belong to,
	// so that they share its build instances.
	ti.CanonicalImportPath = binst[0].CanonicalImportPath

	for _, inst := range binst {
		inst.Files = slices.DeleteFunc(inst.Files, func(f *ast.File) bool {
			if isToolFile(f.Filename) {
				if !included[f.Filename] {
					_ = ti.AddSyntax(f)
					included[f.Filename] = true
				}
				return true
			}
			return false
		})
	}

	insts, err := buildToolInstances(cmd, binst)
	if err != nil {
		return nil, err
	}

	inst := insts[0]
	if len(insts) > 1 {
		inst = cue.Merge(insts...) //lint:ignore SA1019 see buildToolInstances
	}

	// Set the path and ID equal to those of the package from which it is
	// loading, so that the tool files share its hidden fields.
	ti.ImportPath = binst[0].ImportPath
	ti.CanonicalID = binst[0].ID()

	// Compile the imports, unless the tool files failed to load, so that they
	// can resolve them. Unlike [cue.Context.BuildInstance], this leaves their
	// evaluation to the tasks which reference them.
	var importErrs errors.Error
	if ti.Complete() == nil {
		r, _ := value.ToInternal(inst.Value())
		importErrs = r.BuildImports(ti)
	}

	inst = inst.Build(ti) //lint:ignore SA1019 see buildToolInstances
	return inst, errors.Append(importErrs, inst.Err)
}

func shortFile(root string, f *build.File) string {
	dir, _ := filepath.Rel(root, f.Filename)
	if dir == "" {
		return f.Filename
	}
	if !filepath.IsAbs(dir) {
		dir = "." + string(filepath.Separator) + dir
	}
	return dir
}
