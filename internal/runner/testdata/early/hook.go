// Hand-written stand-in for the instrumentation gokaiju generates. It follows
// the protocol of the mutant package: GOKAIJU_MUTANT selects the one active
// mutant, GOKAIJU_COVER names a file to which the first reach of every site
// and probe is appended as "m<id>" / "p<id>" lines.
package early

import (
	"os"
	"strconv"
	"sync"
	"time"
)

var (
	hookActive, _ = strconv.Atoi(os.Getenv("GOKAIJU_MUTANT"))
	hookCover     = os.Getenv("GOKAIJU_COVER")
	hookMu        sync.Mutex
	hookSeen      = map[string]bool{}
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

// hookGuard is the mutation site id for a function that returns x. Mutated, it
// sleeps for an hour when x is 0 and behaves as before for any other x.
func hookGuard(x, id int) int {
	hookReach("m", id)
	if hookActive == id && x == 0 {
		time.Sleep(time.Hour)
	}
	return x
}

// hookSleep is the mutation site id for a call that does nothing; the mutant
// sleeps for d first.
func hookSleep(id int, d time.Duration) {
	hookReach("m", id)
	if hookActive == id {
		time.Sleep(d)
	}
}
