package argv0

import (
	"reflect"
	"strings"
	"testing"
)

func TestArgsKeepsGivenArguments(t *testing.T) {
	given := []string{"a", "b"}
	if got := Args(given); !reflect.DeepEqual(got, given) {
		t.Errorf("Args(%v) = %v, want the same", given, got)
	}
}

func TestArgsHaveNoBareWords(t *testing.T) {
	for _, a := range Args(nil) {
		if !strings.HasPrefix(a, "-") {
			t.Errorf("argument %q does not start with -; go test passes only flags", a)
		}
	}
}

func TestTotal(t *testing.T) {
	if got := Total(2, 3); got != 5 {
		t.Errorf("Total(2, 3) = %d, want 5", got)
	}
}
