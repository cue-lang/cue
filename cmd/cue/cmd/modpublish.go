// Copyright 2023 The CUE Authors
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
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cuelabs.dev/go/oci/ociregistry"
	"cuelabs.dev/go/oci/ociregistry/ocimem"
	"cuelabs.dev/go/oci/ociregistry/ociref"
	ocispecroot "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/internal/mod/modload"
	"cuelang.org/go/internal/mod/semver"
	"cuelang.org/go/internal/vcs"
	"cuelang.org/go/mod/modconfig"
	"cuelang.org/go/mod/modfile"
	"cuelang.org/go/mod/modregistry"
	"cuelang.org/go/mod/module"
	"cuelang.org/go/mod/modzip"
)

func newModUploadCmd(c *Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "publish <version>",
		Short: "publish the current module to a registry",
		Long: `Publish the current module to an OCI registry. It consults
$CUE_REGISTRY to determine where the module should be published (see
"cue help environment" for details). The module must be tidy (see
"cue help mod tidy"), and, unless its source kind is "self", its VCS
state must be clean.

Symbolic links are not published; a warning lists any left out.

When the --dry-run flag is specified, nothing will actually be written
to a registry, but all other checks will take place.

The --json flag can be used to find out more information about the upload.

The --out flag can be used to write the module's contents to a directory
in OCI Image Layout format. See this link for more details on the format:
https://github.com/opencontainers/image-spec/blob/8f3820ccf8f65db8744e626df17fe8a64462aece/image-layout.md
`,
		RunE: mkRunE(c, runModUpload),
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().BoolP(string(flagDryRun), "n", false, "only run simulation")
	cmd.Flags().Bool(string(flagJSON), false, "print verbose information in JSON format (implies --dry-run)")
	cmd.Flags().String(string(flagOut), "", "write module contents to specified directory in OCI Image Layout format (implies --dry-run)")

	return cmd
}

// publishInfo defines the format of the JSON printed by `cue mod publish --json`.
type publishInfo struct {
	Version  string   `json:"version"`
	Ref      string   `json:"ref"`
	Insecure bool     `json:"insecure,omitempty"`
	Files    []string `json:"files"`
	// TODO include metadata too.
}

func runModUpload(cmd *Command, args []string) error {
	ctx := cmd.Context()
	resolver, err := getRegistryResolver()
	if err != nil {
		return err
	}
	dryRun := flagDryRun.Bool(cmd)
	outDir := flagOut.String(cmd)
	useJSON := flagJSON.Bool(cmd)
	if outDir != "" || useJSON {
		dryRun = true
	}
	modRoot, err := findModuleRoot()
	if err != nil {
		return err
	}

	// Ensure that the module is tidy before publishing it.
	// TODO: can we use modload.CheckTidy on the already-parsed modfile.File below?
	// TODO: we might want to provide a "force" flag to skip this check,
	// particularly for cases where one has private deps or pushes to a custom registry.
	reg, err := getRegistry()
	if err != nil {
		return err
	}
	// The tidiness check is informed by cue.mod/local-module.cue even though
	// that file is not part of the published module: publishing a module.cue
	// that a full 'cue mod tidy' would update (for example because
	// local-module.cue selects a higher dependency version) is rejected, so
	// the published version cannot silently lag behind what the main module
	// builds against.
	opts := &modload.TidyOptions{
		LocForPath: dirReplaceLoc(modRoot),
	}
	if err := modload.CheckTidy(ctx, os.DirFS(modRoot), ".", reg, opts); err != nil {
		return suggestModCommand(err)
	}

	modPath := filepath.Join(modRoot, "cue.mod/module.cue")
	modfileData, err := os.ReadFile(modPath)
	if err != nil {
		return err
	}
	mf, err := modfile.Parse(modfileData, modPath)
	if err != nil {
		return err
	}
	if !semver.IsValid(args[0]) {
		return fmt.Errorf("invalid publish version %q; must be valid semantic version (see http://semver.org)", args[0])
	}
	if semver.Canonical(args[0]) != args[0] {
		return fmt.Errorf("publish version %q is not in canonical form", args[0])
	}

	if major := mf.MajorVersion(); semver.Major(args[0]) != major {
		if _, _, ok := ast.SplitPackageVersion(mf.Module); ok {
			return fmt.Errorf("publish version %q does not match the major version %q declared in %q; must be %s.N.N", args[0], major, modPath, major)
		} else {
			return fmt.Errorf("publish version %q does not match implied major version %q in %q; must be %s.N.N", args[0], major, modPath, major)
		}
	}

	mv, err := module.NewVersion(mf.QualifiedModule(), args[0])
	if err != nil {
		return fmt.Errorf("cannot form module version: %v", err)
	}
	if mf.Source == nil {
		// The source field started being a requirement to publish modules in v0.9.0-alpha.2.
		// For backwards compatibility with existing modules which were already being published,
		// we assume that any earlier version means "self", mimicking the old behavior.
		// TODO: perhaps some of this logic, or at least the alpha.2 version, should be in modfile.
		if semver.Compare(mf.Language.Version, "v0.9.0-alpha.2") < 0 {
			mf.Source = &modfile.Source{Kind: "self"}
		} else {
			return fmt.Errorf("publishing a module requires declaring which of its files to include; see the --source flag in 'cue help mod edit'")
		}
	}
	zf, err := os.CreateTemp("", "cue-publish-")
	if err != nil {
		return err
	}
	defer os.Remove(zf.Name())
	defer zf.Close()

	// TODO verify that all dependencies exist in the registry.

	var meta *modregistry.Metadata
	var linkCandidates []string // for moduleSymlinks

	switch mf.Source.Kind {
	case "self":
		if err := modzip.CreateFromDir(zf, mv, modRoot); err != nil {
			return err
		}
		//lint:ignore SA1019 no replacement API yet
		checked, err := modzip.CheckDir(modRoot)
		if err != nil {
			return err
		}
		for _, f := range checked.Omitted {
			rel, err := filepath.Rel(modRoot, f.Path)
			if err != nil {
				return err
			}
			linkCandidates = append(linkCandidates, filepath.ToSlash(rel))
		}
	default:
		vcsImpl, err := vcs.New(mf.Source.Kind, modRoot)
		if err != nil {
			return err
		}
		status, err := vcsImpl.Status(ctx, modRoot)
		if err != nil {
			return err
		}
		if status.Uncommitted {
			// TODO implement --force to bypass this check
			return fmt.Errorf("VCS state is not clean")
		}
		files, err := vcsImpl.ListFiles(ctx, modRoot)
		if err != nil {
			return err
		}
		if !slices.Contains(files, "cue.mod/module.cue") {
			// We read the module file from disk above, and the VCS reported no
			// uncommitted changes, so the file can only be missing here because
			// the VCS is ignoring it.
			return fmt.Errorf("cue.mod/module.cue is not tracked by %s; the module directory may be ignored", mf.Source.Kind)
		}

		archive := make([]pathAbsPair, len(files))
		for i, f := range files {
			archive[i] = pathAbsPair{
				path: f,
				abs:  filepath.Join(modRoot, f),
			}
		}

		// Do we have a LICENSE at the root of the module? If not try to grab one
		// from the root of the VCS repo, first ensuring that git is clean with
		// respect to that file too.
		//
		// TODO: work out whether we can/should consider alternative spellings of
		// "LICENSE" here. For example with .txt extensions. For context
		// https://go.dev/ref/mod#vcs-license says:
		//
		// This special case allows the same LICENSE file to apply to all modules
		// within a repository. This only applies to files named LICENSE
		// specifically, without extensions like .txt. Unfortunately, this cannot
		// be extended without breaking cryptographic sums of existing modules;
		// see Authenticating modules. Other tools and websites like pkg.go.dev
		// may recognize files with other names.
		//
		// https://pkg.go.dev/golang.org/x/pkgsite/internal/licenses#pkg-variables
		// has a much longer list of files.
		haveLICENSE := slices.Contains(files, "LICENSE")
		if !haveLICENSE && modRoot != vcsImpl.Root() {
			licenseFile, err := rootLICENSEFile(ctx, vcsImpl)
			if err != nil {
				return err
			}
			if licenseFile != "" {
				archive = append(archive, pathAbsPair{
					path: "LICENSE",
					abs:  licenseFile,
				})
			}
		}

		//lint:ignore SA1019 no replacement API yet
		if err := modzip.Create(zf, mv, archive, pathAbsPairIO{}); err != nil {
			return err
		}
		linkCandidates = files
		meta = &modregistry.Metadata{
			VCSType:       mf.Source.Kind,
			VCSCommit:     status.Revision,
			VCSCommitTime: status.CommitTime,
		}
	}
	symlinks, err := moduleSymlinks(modRoot, linkCandidates)
	if err != nil {
		return err
	}
	for _, ext := range cmd.extensions {
		if ext.BeforePublish == nil {
			continue
		}
		if err := ext.BeforePublish(ctx, cmd, modRoot); err != nil {
			return err
		}
	}
	info, err := zf.Stat()
	if err != nil {
		return err
	}

	var pubResolver modregistry.Resolver = resolver
	// With --dry-run, publish to an in-memory registry instead,
	// from which we can obtain what would have been written.
	mem := ocimem.New()
	if dryRun {
		pubResolver = dryRunResolver{resolver, mem}
	}
	rclient := modregistry.NewClientWithResolver(pubResolver)
	if err := rclient.PutModuleWithMetadata(ctx, mv, zf, info.Size(), meta); err != nil {
		return err
	}
	loc, ok := resolver.ResolveToLocation(mv.BasePath(), mv.Version())
	if !ok {
		panic("unreachable: ResolveToLocation failed when publishing succeeded")
	}
	ref := ociref.Reference{
		Host:       loc.Host,
		Repository: loc.Repository,
		Tag:        loc.Tag,
	}
	if outDir != "" {
		if err := writeImage(ctx, mem, ref, outDir); err != nil {
			return err
		}
	}

	// The published module is built from cue.mod/module.cue alone; any
	// development-time configuration in cue.mod/local-module.cue (such as
	// module replaces) is not part of the published module. Warn if the
	// file is present so that its absence from the published module is not a
	// surprise.
	if _, err := os.Stat(filepath.Join(modRoot, "cue.mod", "local-module.cue")); err == nil {
		// Note: write via ErrOrStderr rather than Stderr so that this
		// informational note does not set a non-zero exit code.
		fmt.Fprintln(cmd.ErrOrStderr(), "note: cue.mod/local-module.cue is not published; it only affects local development")
	}

	// Loading and embedding follow symbolic links, so a module relying on them
	// works locally but breaks once published. This does not set the exit code.
	if len(symlinks) > 0 {
		stderr := cmd.ErrOrStderr()
		fmt.Fprintln(stderr, "warning: symbolic links are not published:")
		for _, name := range symlinks {
			fmt.Fprintf(stderr, "    %s\n", name)
		}
	}

	// Do not output full OCI references by default without --json, as sources
	// like git may cause non-deterministic digests due to commit hashes
	// including timestamps. Most users shouldn't care about full digests in
	// most cases, and any non-determinism causes issues for reproducible guides
	// such as those under cuelang.org.
	//
	// TODO: implement -v or similar to include the full ociref.Reference form.
	switch {
	case useJSON:
		desc, err := mem.ResolveTag(ctx, ref.Repository, ref.Tag)
		if err != nil {
			return err
		}
		ref.Digest = desc.Digest
		z, err := zip.NewReader(zf, info.Size())
		if err != nil {
			return err
		}
		info := publishInfo{
			Version:  mv.String(),
			Ref:      ref.String(),
			Insecure: loc.Insecure,
			Files:    make([]string, len(z.File)),
		}
		for i, f := range z.File {
			info.Files[i] = f.Name
		}
		data, err := json.MarshalIndent(info, "", "\t")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		os.Stdout.Write(data)
	case outDir != "":
		fmt.Printf("wrote image for %s to %s\n", mv, outDir)
	case dryRun:
		fmt.Printf("dry-run published %s to %v\n", mv, ref)
	default:
		fmt.Printf("published %s to %v\n", mv, ref)
	}
	return nil
}

// moduleSymlinks returns the sorted symbolic links among files, which are
// slash-separated paths relative to modRoot, leaving out any in nested modules.
// Nested modules are found from files, as in [modzip.Create], and not from disk,
// where a cue.mod directory may not be tracked by the VCS.
func moduleSymlinks(modRoot string, files []string) ([]string, error) {
	inNested := func(name string) bool {
		return slices.ContainsFunc(files, func(file string) bool {
			dir, ok := strings.CutSuffix(file, "/cue.mod/module.cue")
			return ok && strings.HasPrefix(name, dir+"/")
		})
	}
	var symlinks []string
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(modRoot, name))
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 && !inNested(name) {
			symlinks = append(symlinks, name)
		}
	}
	slices.Sort(symlinks)
	return symlinks, nil
}

// rootLICENSEFile returns the absolute path of a LICENSE file if one
// exists under the control of vcsImpl, and that file is "clean" with
// respect to the current commit. If no LICENSE file exists, then an
// empty string is returned.
func rootLICENSEFile(ctx context.Context, vcsImpl vcs.VCS) (string, error) {
	licenseFile := filepath.Join(vcsImpl.Root(), "LICENSE")

	// relLicenseFile is used in a couple of error situations below
	relLicenseFile := func() string {
		rel, err := filepath.Rel(rootWorkingDir(), licenseFile)
		if err == nil {
			return rel
		}
		return licenseFile
	}

	licenseFileInfo, err := os.Lstat(licenseFile)
	if err != nil {
		// If the LICENSE file does not exist, this is not an error. We just
		// have nothing to include.
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if !licenseFileInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", relLicenseFile())
	}

	// Verify that the LICENSE file is "clean" with respect to the commit
	status, err := vcsImpl.Status(ctx, licenseFile)
	if err != nil {
		return "", err
	}
	if status.Uncommitted {
		return "", fmt.Errorf("VCS state is not clean for %s", relLicenseFile())
	}

	return licenseFile, nil
}

// pathAbsPair is the pair of a path (in a zip archive) and the absolute
// filepath on disk of the file that will be placed at that path.
type pathAbsPair struct {
	path string
	abs  string
}

// pathAbsPairIO implements [modzip.FileIO] for [pathAbsPair] paths.
type pathAbsPairIO struct{}

func (pathAbsPairIO) Path(p pathAbsPair) string {
	return filepath.ToSlash(p.path)
}

func (pathAbsPairIO) Lstat(p pathAbsPair) (fs.FileInfo, error) {
	return os.Lstat(p.abs)
}

func (pathAbsPairIO) Open(p pathAbsPair) (io.ReadCloser, error) {
	return os.Open(p.abs)
}

// dryRunResolver resolves modules as usual, including acquiring their
// registry, but directs all operations to an in-memory registry instead.
type dryRunResolver struct {
	*modconfig.Resolver
	mem ociregistry.Interface
}

// ResolveToRegistry implements [modregistry.Resolver].
func (r dryRunResolver) ResolveToRegistry(mpath, vers string) (modregistry.RegistryLocation, error) {
	loc, err := r.Resolver.ResolveToRegistry(mpath, vers)
	if err != nil {
		return modregistry.RegistryLocation{}, err
	}
	loc.Registry = r.mem
	return loc, nil
}

// writeImage creates the directory outDir with the tagged image in reg that
// ref refers to, in the OCI image layout format. See
// https://github.com/opencontainers/image-spec/blob/8f3820ccf8f65db8744e626df17fe8a64462aece/image-layout.md.
func writeImage(ctx context.Context, reg ociregistry.Interface, ref ociref.Reference, outDir string) error {
	if err := os.Mkdir(outDir, 0o777); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, ocispec.ImageLayoutFile), []byte(`
{
    "imageLayoutVersion": "1.0.0"
}
`[1:]), 0o666); err != nil {
		return err
	}
	writeBlob := func(r ociregistry.BlobReader, err error) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		defer r.Close()
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		dig := r.Descriptor().Digest
		dir := filepath.Join(outDir, ocispec.ImageBlobsDir, string(dig.Algorithm()))
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return nil, err
		}
		return data, os.WriteFile(filepath.Join(dir, dig.Encoded()), data, 0o666)
	}
	r, err := reg.GetTag(ctx, ref.Repository, ref.Tag)
	manifestData, err := writeBlob(r, err)
	if err != nil {
		return err
	}
	var manifest ociregistry.Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return err
	}
	for _, desc := range append(manifest.Layers, manifest.Config) {
		if _, err := writeBlob(reg.GetBlob(ctx, ref.Repository, desc.Digest)); err != nil {
			return err
		}
	}

	desc := r.Descriptor()
	desc.Annotations = map[string]string{ocispec.AnnotationRefName: ref.Tag}
	data, err := json.MarshalIndent(ocispec.Index{
		Versioned: ocispecroot.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{desc},
	}, "", "\t")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, ocispec.ImageIndexFile), append(data, '\n'), 0o666)
}
