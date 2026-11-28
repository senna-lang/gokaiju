// Hand-written stand-in for the instrumentation gokaiju generates. It follows
// the protocol of the mutant package: GOKAIJU_MUTANT selects the one active
// mutant, GOKAIJU_COVER names a file to which the first reach of every site
// and probe is appended as "m<id>" / "p<id>" lines.
package marked

import (
	"os"
	"strconv"
	"sync"
)

var (
	hookActive, _ = strconv.Atoi(os.Getenv("GOKAIJU_MUTANT"))
	hookCover     = os.Getenv("GOKAIJU_COVER")
	hookMu        sync.Mutex
	// hookSeen is what was reached in the current section: the part of the
	// cover file after the latest test line, or before the first.
	hookSeen = map[string]bool{}
)

func hookReach(prefix string, id int) {
	if hookCover == "" {
		return
	}
	line := prefix + strconv.Itoa(id)
	hookMu.Lock()
	defer hookMu.Unlock()
	if hookSeen[line] {
		return
	}
	hookSeen[line] = true
	f, err := os.OpenFile(hookCover, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		panic(err)
	}
}

// hookStartTest opens a section: it writes the test line of the top-level test
// that starts and forgets what was reached before, so that every site is
// recorded once per section.
func hookStartTest(name string) {
	if hookCover == "" {
		return
	}
	hookMu.Lock()
	defer hookMu.Unlock()
	hookSeen = map[string]bool{}
	f, err := os.OpenFile(hookCover, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if _, err := f.WriteString("t" + name + "\n"); err != nil {
		panic(err)
	}
}

// hookProbe records that the function containing probe id was entered.
func hookProbe(id int) { hookReach("p", id) }

// hookAdd is the mutation site id for a + b; the mutant is a - b.
func hookAdd(a, b, id int) int {
	hookReach("m", id)
	if hookActive == id {
		return a - b
	}
	return a + b
}
