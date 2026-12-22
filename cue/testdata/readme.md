# Inline Test Attributes

This is the reference for the **inline assertion** system implemented in
`internal/cuetxtar/inline.go`, which any `.txtar` archive under
`cue/testdata` may use. The [inlinetest](inlinetest/) directory holds its
reference test suite, each archive exercising a distinct feature area.

---

## Overview

Inline assertion mode replaces golden-file comparison with `@test(...)`
attributes written directly in the `.cue` source of a txtar archive.  The
runner detects inline mode automatically wherever it is enabled (`Inline:
true` on a `cuetxtar.TxTarTest`, as in `TestEvalV3`): if any `.cue` file in
the archive contains at least one `@test(...)` attribute, the archive is
processed as an inline test.  Archives with no `@test` attributes continue to
use golden-file comparison unchanged.

There are two syntactic positions for `@test(...)` attributes:

---

## Inline form

A `@test(...)` *field attribute* placed on a top-level field makes that field a
self-contained test case.  The field name becomes the sub-test name.

```cue
// basic.txtar — in.cue

simpleInt: 42             @test(eq, 42)
simpleStr: "hello"        @test(eq, "hello")
errField:  1 & 2          @test(err)
kindInt:   int            @test(kind=int)
```

Do not attach a field attribute after a closing brace — `} @test(eq, ...)`.
Write it as a trailing decl attribute inside the struct instead, as
`struct_eq.txtar` does.

A field with a dynamic label, such as `(k): v` or a pattern constraint
`[string]: v`, has no fixed path, so the runner reports any `@test` within it.
Assert on the enclosing struct instead, with `at=` naming a field that a dynamic
label resolves to. Note that `a: [string]: v @test(...)` attaches the attribute
to the pattern, not to `a`.

---

## File-level form

A `@test(eq, VALUE)` *decl attribute* at the top level of a `.cue` file checks
the **entire file's** evaluated value against `VALUE`.  All fields are
implicitly covered — no per-field `@test` is required.

```cue
// decl_eq.txtar — in.cue

a: 1
b: a + 1
c: {
    x: "hello"
    y: b
}
@test(eq, {
    a: 1
    b: 2
    c: {
        x: "hello"
        y: 2
    }
})
```

This form is useful when:

- Pattern constraints contribute to the output (e.g. `{[X=string]: baz: X}`),
  so per-field annotation would miss the constraint's effect.
- The test is a simple whole-file check and per-field annotation would be
  redundant.
- Individual fields may still carry field-level `@test` attributes alongside
  the file-level `@test`; both are checked.

---

## Directives

Several assertions of one kind on the same field, such as two `eq` or two
`err` directives, are each checked; give distinct `at=` paths to assert errors
on several sub-fields.

A directive or argument which the runner does not know, such as `cycle` in
`@test(err, cycle)` where `code=cycle` was meant, is reported as an error.
So is a directive written with a value it does not take, as in `@test(eq=1)`,
or without the value it needs, as in `@test(shareID)`.

### `eq` — exact equality

```cue
simple: 42 @test(eq, 42)   // inline: argument is a CUE expression
```

Comparison uses `internal/core/diff`.  Insignificant differences (field
ordering, let-binding substitution, comment presence) are ignored.  Error
*message text* is ignored; error *kind* and *code* are compared.  An `int`
and a `float` are different values, so `1` does not match `1.0`.

An expected `_|_` matches any error, incomplete or not, but not a
non-concrete value such as `int`, and an error matches nothing else. This
holds for a struct which is itself an error but keeps its fields, as with an
unsatisfied `struct.MinFields`: write it as `_|_ @test(err, code=incomplete)`,
or as `{_|_, @test(err, ...), ...}`, whose other fields are then not
compared. A struct whose only errors are in its fields matches a struct
literal which asserts those errors on the fields.

#### Pattern and element constraints

A struct literal listing pattern constraints, such as `{[string]: int}`,
requires the value to have exactly those patterns. One listing none does
not check the value's patterns.

A list literal ending in an ellipsis, such as `[...int]` or `[1, ...int]`,
requires the value to be an open list with a single element constraint equal
to the ellipsis type. One without an ellipsis does not check the value's
openness or element constraints.

#### Hidden fields in `eq` struct literals

When the expected value of an `@test(eq, {...})` contains a hidden field that
belongs to a named package, append `$<pkgname>` to the field name to select
the correct package scope:

```cue
// package foobar

#Spec: {
    _vars: {something: string}
    data: yaml.Marshal(_vars.something)
}

Val: #Spec & {
    _vars: something: "var-string"
} @test(eq, {
    _vars$foobar: something: "var-string"   // _vars scoped to package "foobar"
    data: "var-string\n"
})
```

Without the `$foobar` qualifier the comparison engine would look for an
anonymous hidden field `_vars` (i.e. `cue.Hid("_vars", "_")`).  With it,
the engine resolves `cue.Hid("_vars", "foobar")`, which matches the
`_vars(:foobar)` field produced by the CUE compiler for `package foobar`
sources.

The `$pkg` suffix is only meaningful in `@test(eq, {...})` expected-value
struct literals and in `at=` paths.  It is not valid CUE syntax in regular
source files.

---

### `err` — error assertion

```cue
errField:  1 & 2          @test(err)
errCycle:  errCycle + 1   @test(err, code=cycle)
errMsg:    1 & 2          @test(err, contains="conflicting")
```

Optional arguments:

| Argument | Meaning |
|----------|---------|
| `code=<c>` | error code must match (`cycle`, `eval`, `incomplete`, …) |
| `contains="s"` | error message must contain substring `s` |
| `any` | at least one *descendant* has the error (requires `code=`) |
| `at=<path>` | navigate to sub-path before checking error (e.g. `at=a.b`) |
| `path=<path>` | the path the error reports as its own location (see below) |
| `pos=[...]` | error positions must match (see below) |
| `args=[...]` | Msg() args must contain the listed values (see below) |
| `suberr=(...)` | sub-error spec for multi-error values (see below) |

#### `at=<path>` — assert error at sub-path

Navigates to the given CUE path (relative to the annotated field) before
checking for the error. Useful when the error occurs in a nested field that
cannot be directly annotated:

```cue
outer: {
    inner: bad: string & int
} @test(err, at=inner.bad, code=eval, contains="conflicting values")
```

Hidden fields are written as `_name`, or `_name$pkg` for a named package, as
in `@test(eq, {...})` bodies.

#### `path=<path>` — the error's own path

Asserts the dotted CUE path the error reports via `errors.Error.Path()`.
This is distinct from `at=`, which navigates to a sub-value before checking;
`path=` checks what the error says about itself, wherever it was found.

`CUE_UPDATE=1` writes `path=` automatically, omitting it when it would be
redundant: when the error's path equals the annotated field's path, and when
the `at=` value is a path-boundary suffix of the error path (`at=w.y.z.b.E`
suppresses `path=fieldNotAllowed.t3.w.y.z.b.E`). It is also accepted inside
`suberr=(...)`, which is often the only way to tell sub-errors apart:

```cue
x: ({a: int & string} | {b: int & bool}) @test(err,
    suberr=(path=x.a, contains="string"),
    suberr=(path=x.b, contains="bool"))
```

#### `pos=[...]` — error positions

Specifies expected error positions. Each position is written as `deltaLine:col`
relative to a base line, or `file:line:col` for positions in other files.
Positions are matched **order-independently** — the order of specs does not
need to match the order of actual positions. Specs are separated by
commas:

```cue
bad: x & y @test(err, code=eval, pos=[0:5, 0:9])
```

The base line depends on where the `@test` attribute sits:

| Attribute | Base line |
|-----------|-----------|
| field attribute | the line where the field starts |
| decl attribute inside a struct | the line of the struct's opening `{` |
| file-level decl attribute | the line where the attribute starts |

A `@test(err, pos=...)` nested in a `@test(eq, {...})` body uses the base line
of the enclosing `eq` attribute; below, `b`'s positions are relative to `s: {`:

```cue
s: {
	b: 1 & 2
	@test(eq, {b: _|_ @test(err, code=eval, pos=[1:5, 1:9])})
}
```

`pos=[]` is a fill-in placeholder. Running with `CUE_UPDATE=1` writes the
actual positions. Running with `CUE_UPDATE=force` overwrites existing
non-empty `pos=` specs too.

#### `args=[v1, v2, ...]` — Msg() argument check

Checks that the values returned by the error's `Msg()` method include
all listed strings (matched via `fmt.Sprint`, **order-independent**,
**subset check**):

```cue
e: [] & 4 @test(err, code=eval, contains="conflicting values", args=[list, int])
```

Design note: `args=` is a **subset check** — extra actual arguments not
listed in `args=` are allowed. This is intentional: `args=` is for
verifying the arguments that matter (e.g. type names) without having to
enumerate every argument. Arguments that happen to vary in order across
implementations can be checked without also repeating arguments already
covered by `contains=`.

If you need to verify the exact set of arguments, list all of them:

```cue
e: [3][-1] @test(err, code=eval, args=[-1])   // only one arg — effectively exact
```

#### `suberr=(...)` — sub-error specs

For errors composed of multiple sub-errors (typically failed disjunctions),
each `suberr=(...)` spec matches one sub-error **order-independently**.
The body accepts `contains=`, `path=`, `pos=` and `args=`, as in
`@test(err, ...)`. A sub-error has no error code of its own, so `code=` belongs
on the enclosing `@test(err, ...)` only; `at=`, `any` and nested `suberr=` are
not accepted either:

```cue
x: null | {n: 3}
x: #empty & {n: 3} @test(err, code=eval,
    suberr=(contains="conflicting values", args=[struct, null]),
    suberr=(contains="not allowed"))
```

Matching is two-pass:
1. Specs with non-empty `pos=` are matched first (position is a stronger
   discriminator than `contains=`).
2. Remaining specs are matched by `contains=` against unmatched actual
   sub-errors.

`pos=[]` placeholders inside `suberr=(...)` trigger write-back on
`CUE_UPDATE=1`. All position updates for the same `@test` attribute are
applied atomically.

### `kind` — value kind

```cue
kindInt:  int    @test(kind=int)
kindMixed: int | string  @test(kind=int|string)
```

### `closed` — struct openness

```cue
closedTrue:  close({x: 1}) @test(closed)
closedFalse: {x: 1}        @test(closed=false)
```

### `allows` — field allowance

Checks whether `val.Allows(sel)` returns the expected result for the given
selector expression. Valid on struct and list values. Several `allows`
directives on one field are independent assertions, one per selector.

```cue
openStruct:   {a: 1}        @test(allows, b)           // open: any field allowed
knownField:   close({a: 1}) @test(allows, a)           // closed: known field allowed
unknownField: close({a: 1}) @test(allows=false, b)     // closed: unknown field denied
anyPattern:   {[string]: 1} @test(allows, string)      // any-string pattern allowed
openList:     [...]         @test(allows, int)         // open list: int index allowed
```

| Selector form | Meaning |
|---------------|---------|
| `foo` | Regular field (by name) |
| `"foo"` | String field (literal name, including reserved words) |
| `#Def` | Definition field |
| `string` | Any-string pattern (`cue.AnyString`) |
| `int` | Any-index pattern (`cue.AnyIndex`) |

### `debugCheck` — debug-printer output

```cue
debugScalar: 42    @test(debugCheck, "(int){ 42 }")
debugStruct: {a: 1} @test(debugCheck, "(struct){\n  a: (int){ 1 }\n}")
```

Compares the string output of `internal/core/debug`'s printer applied to the
evaluated value.  Useful for verifying internal representation details that `eq`
does not capture.  `@test(debugCheck)` with no expected output is a fill-in
placeholder; `CUE_UPDATE=force` overwrites a mismatched expectation.

### `debug` — informational debug-printer annotation

```cue
result: {a: 1} @test(debug, "(struct){\n  a: (int){ 1 }\n}")
```

Records the debug-printer output as an informational annotation.  Unlike
`debugCheck`, a mismatch does **not** fail the test — it only logs and
auto-updates when `CUE_UPDATE=1` is set.  Useful for documenting what
internal representation a value produces without locking the test to it.

### `skip` — skip a test case

```cue
wip: someExpr @test(skip, why="not yet implemented")
```

A skip covers the subtree of the path it annotates: a top-level field's whole
sub-test, or only the assertions at and below a nested path. A top-level field
whose assertions are all skipped is reported as skipped too. The reason is
taken from `why=`, else `hint=`. A versioned form `skip:v3` skips only under
evaluator version `v3`.

### `permute` — field-order independence

Asserts that the marked fields produce the same result in all N! orderings.
The runner logs the number of permutations evaluated for each group via
`t.Logf`. Each ordering evaluates only the struct holding the group and what it
depends on, not the other tests in the archive. Hence it misses an order
dependence which only shows once a field outside the struct is evaluated first.
Nor does the struct get an error from an enclosing closed struct which does not
allow it, so do not permute a struct whose `@test(err)` expects that error.

A group may have at most five fields, which is 120 orderings. In a larger
struct, mark only the fields whose order matters.

Two placement forms:

```cue
// Field attribute form: mark each field to include in the permutation set.
permuteStruct: {
    x: y + 1 @test(permute)
    y: 2     @test(permute)
    @test(eq, {x: 3, y: 2})
}

// Decl attribute form: permute all fields in the struct.
// The optional count=N option asserts the number of permutations (N!).
// count= (empty) is a fill-in placeholder auto-updated by CUE_UPDATE=1.
permuteStruct: {
    @test(permute, count=6)
    a: b + c
    b: 1
    c: 2
    @test(eq, {a: 3, b: 1, c: 2})
}
```

In the field attribute form, any one of the group's attributes may carry the
`count=N` option. `CUE_UPDATE=1` inserts a missing count automatically;
`CUE_UPDATE=force` also overwrites a wrong one.

### `todo` — expected-to-fail wrapper

```cue
result: broken @test(eq, 42) @test(todo, p=1, why="evaluator bug #123")
```

Marks the annotated field as expected-to-fail: all directives still run, but
failures are suppressed (logged, not reported as errors).  If all directives
pass, the runner emits a WARNING that `@test(todo)` may no longer be needed.

### `eq:todo` — expected future value

```cue
v: gotWrong @test(eq, gotWrong) @test(eq:todo, expectedRight)
```

Documents what the field *should* evaluate to once a known issue is fixed.  A
mismatch is not a test failure (logged as "still failing"); a match emits a
WARNING suggesting the annotation be promoted to `@test(eq, ...)`.

### `err:todo` — expected future error

```cue
x: 42 @test(eq, 42, incorrect) @test(err:todo, p=1, code=eval)
```

Like `eq:todo` but for error assertions.  A mismatch (field does not yet
produce the expected error) is logged as "still failing", not a failure.  A
match emits a WARNING to upgrade the annotation.

### `incorrect` — document known-incorrect behavior

```cue
x: 42 @test(eq, 42, incorrect)
x: 1/0 @test(err, code=eval, incorrect)
```

Applicable to any assertion directive.  Marks the assertion as documenting the
evaluator's *current* output even though that output is known to be wrong.

- Passes (documented wrong value still present): logs `NOTE: ... matches (documented as known incorrect behavior)`. No test failure.
- Fails (behavior has changed): **test fails** — any change needs attention (may be a fix or a new regression).

Typical pattern: pair with `err:todo` to record both the current wrong value
and the expected correct behavior:

```cue
x: 42 @test(eq, 42, incorrect) @test(err:todo, p=1, code=eval)
```

The `:todo` qualifier is available on `eq`, `err`, `kind`, `closed`, `allows`,
`debugCheck` and `shareID`.

### `p=N` — fix priority

```cue
x: 42 @test(eq:todo, 99, p=1)
x: 1/0 @test(err:todo, p=0, code=eval)
result: bad @test(eq, bad) @test(todo, p=2, why="cleanup")
```

Attaches a numeric priority to any `:todo` directive.  `p=0` is critical,
`p=1` important, `p=2` good-to-have.  Purely informational — shown in log
output; does not affect pass/fail behavior.

### `hint="..."` — note logged on failure

```cue
a: c: 1 @test(err, code=eval, contains="field not allowed",
    hint="v3 only reports the direct definition position; see out/todo.txt")
```

Accepted by any directive. The text is logged as an extra note when the
directive fails, and is the place to explain why the expected result is
correct despite appearances, or which known evaluator difference produced
it. Anyone diagnosing such a failure should read the hint before changing
either the test or the evaluator.

### `desc` — human-readable description

```cue
myTest: {v: "ok"} @test(desc="description") @test(eq, {v: "ok"})
```

Purely a documentation annotation — does not affect the sub-test name or
produce any assertion.

---

## `shareID` — vertex sharing assertion

`@test(shareID=name)` asserts that all fields annotated with the same
`name` share the same underlying `*adt.Vertex` (pointer identity after
following indirections):

```cue
a: {x: 1}
b: a
@test(eq, {
    a: {x: 1} @test(shareID=A)   // first occurrence: eq check runs normally
    b: a       @test(shareID=A)   // subsequent occurrences: eq check skipped
})
```

Rules:
- The **first** field with a given `shareID` name has its eq check run
  normally (so every value-expr pair is validated at least once).
- **Subsequent** fields with the same name skip the eq check — their
  expression is treated as documentation only.
- The sharing assertion itself runs after all eq checks.

`@test(shareID=name)` may also annotate the fields directly, which is the
only option when the fields carry no `@test(eq, {...})` body:

```cue
#T: ["d", ...#T] @test(shareID=T)
x: #T            @test(shareID=T)
```

`@test(shareID:todo=name)` on a field marks the whole group as expected to
fail. Members without the qualifier belong to that group too, and are also
checked as a plain group. A group that is not shared is logged as "still
failing"; one that is shared emits a WARNING and, under `CUE_UPDATE`, has
`:todo` dropped from its attributes.

---

## Empty placeholder and `CUE_UPDATE`

`@test()` (empty body) is a fill-in placeholder.  Running with `CUE_UPDATE=1`
evaluates the field and rewrites the attribute in the source file:

| Evaluated result | Rewritten attribute |
|------------------|---------------------|
| Value            | `@test(eq, <value>)` |
| Error            | `@test(err, code=<code>, contains="<msg>")` |

`CUE_UPDATE=diff` fails with a diff wherever `CUE_UPDATE=1` *would* write,
without modifying any files, so a passing diff run proves that every
placeholder is filled and every documentary section (e.g. `out/errors.txt`)
is up to date; CI runs the tests this way.  `CUE_UPDATE=force` overwrites
unconditionally, including non-empty `pos=` specs that would normally
require manual review.

The `out/errors.txt` section needs no manual upkeep: `CUE_UPDATE=1` inserts it
after the last input file once the archive produces errors, updates it in place
as they change, and removes it when they are gone.

---

## Version-specific overrides

Any directive may carry a `:vN` suffix to apply only under that evaluator
version.  When both a versioned and unversioned form appear on the same field,
the versioned form takes precedence.  `v3` is currently the only evaluator
version, under every test configuration, and the only accepted suffix
besides `:todo`; any other suffix, such as `:V3`, is an error.  So is any
suffix on a directive within an `@test(eq, {...})` body, where it would have
no effect:

```cue
// v3 overrides 42 with 43.
myField: someExpr @test(eq, 42) @test(eq:v3, 43)

// Skip under v3.
wip: someExpr @test(eq, 42) @test(skip:v3, why="known regression")
```

---

## Archives that cannot use inline mode

The runner has to compile an archive's source to reach its attributes, so a
file which produces compile errors of its own — arithmetic on abstract types
such as `string + ":" + string`, or comparisons such as `string == number` —
cannot carry inline assertions and stays in golden-file form.

Where inline mode is enabled, an archive with no `@test` directives must say
why in its archive comment, so that unconverted files cannot be added
silently:

```
#inlinetest:exclude the file does not compile on its own
```

---

## Files in the inlinetest directory

| File | Feature area |
|------|-------------|
| `struct_eq.txtar` | Struct-level `@test(eq, ...)` as decl attribute |
| `decl_eq.txtar` | File-level `@test(eq, ...)`: whole-file equality check |
| `decl_eq_pattern.txtar` | File-level `@test(eq, ...)` with pattern constraints |
| `decl_eq_mixed.txtar` | File-level `@test(eq, ...)` coexisting with field-level `@test` |
| `closedness.txtar` | `closed` assertions |
| `validators.txtar` | Builtin validators under inline assertions |
| `hidden_fields.txtar` | Hidden fields in `@test(eq, {...})` bodies |
| `permute.txtar` | Structural `permute` groups |
| `structural.txtar` | Tests converted from structural to inline form |
| `debug.txtar` | `debugCheck` printer output |

---

## Running the tests

```bash
# Run all inlinetest cases under the v3 evaluator
go test -run TestEvalV3 ./internal/core/adt

# Run a single sub-test
go test -run TestEvalV3/inlinetest/basic ./internal/core/adt

# Fill empty @test() placeholders
CUE_UPDATE=1 go test -run TestEvalV3/inlinetest ./internal/core/adt
```
