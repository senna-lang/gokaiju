// Package mutant defines the data shared by every stage of gokaiju: what a
// mutant is, how it is going to be executed, what its verdict was, and the
// environment protocol between gokaiju and an instrumented test binary.
//
// It holds no logic beyond that vocabulary, so that discovery, execution and
// reporting can be developed and tested independently.
package mutant

// Status is the verdict of a mutant. The strings are the ones gremlins writes
// to its JSON report.
type Status string

const (
	Killed     Status = "KILLED"
	Lived      Status = "LIVED"
	NotCovered Status = "NOT COVERED"
	TimedOut   Status = "TIMED OUT"
	NotViable  Status = "NOT VIABLE"
)

// Type is the mutation operator. The strings are gremlins' type names.
type Type string

const (
	ArithmeticBase       Type = "ARITHMETIC_BASE"
	ConditionalsBoundary Type = "CONDITIONALS_BOUNDARY"
	ConditionalsNegation Type = "CONDITIONALS_NEGATION"
	IncrementDecrement   Type = "INCREMENT_DECREMENT"
	InvertNegatives      Type = "INVERT_NEGATIVES"
)

// Mode says how a mutant is executed.
type Mode int

const (
	// Embedded mutants are compiled into the shared test binary behind a
	// runtime switch and activated with EnvActive.
	Embedded Mode = iota
	// Fallback mutants cannot be a runtime branch (constant expressions, forms
	// the instrumentation cannot type); each gets a test binary of its own.
	Fallback
	// Rejected mutants are known not to compile without building them; their
	// Status is NotViable from the start.
	Rejected
	// Excluded mutants were dropped from their plan (schemata.Plan.Keep): they
	// are not built, run or reported.
	Excluded
)

// Mutant is one mutation of one operator token.
type Mutant struct {
	// ID is unique within a package and starts at 1. IDs follow source order
	// (file name, then offset, then Type), so they are stable across runs.
	ID int
	// File is the absolute path of the source file.
	File string
	// Line and Column are the 1-based position of the operator token.
	Line, Column int
	Type         Type
	// Original and Replacement are the operator tokens, e.g. "<" and "<=".
	Original, Replacement string
	Mode                  Mode
	// Probe is the ID of the reach probe placed immediately before the
	// statement that contains a Fallback mutant, so the probe is reached when
	// that statement is. It is 0 when the mutant is outside any function
	// (package-level declarations), in which case it counts as always reached.
	// Embedded mutants report reach under their own ID and leave this 0.
	Probe  int
	Status Status
}

// Environment protocol of an instrumented test binary.
const (
	// EnvActive holds the ID of the one Embedded mutant to activate. Unset,
	// empty or "0" runs the original behaviour.
	EnvActive = "GOKAIJU_MUTANT"
	// EnvCover holds the path of a file to which the binary appends lines as
	// they happen (unbuffered, so they survive os.Exit and panics). Unset or
	// empty records nothing.
	//
	// A reach line is CoverMutantPrefix or CoverProbePrefix followed by the
	// decimal ID. A test line is CoverTestPrefix followed by the name of a
	// top-level test function, written when that function starts; it opens a
	// section. Each site or probe is recorded once per section: the first
	// time it is reached after the latest test line, or before any test line
	// (package initialisation, TestMain).
	//
	// Test lines are only written by a binary whose instrumentation said it
	// marks every top-level test (see schemata.Plan.MarksTests). In such a
	// binary, with tests run one after the other, the reach lines of a
	// section are those of that test; reach from goroutines an earlier test
	// left running lands in a later section, which only adds to it.
	EnvCover = "GOKAIJU_COVER"

	CoverMutantPrefix = "m"
	CoverProbePrefix  = "p"
	CoverTestPrefix   = "t"
)
