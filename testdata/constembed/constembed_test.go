package constembed

import (
	"testing"
	"time"
)

func TestNotFound(t *testing.T) {
	if got := NotFound(); got != -1 {
		t.Errorf("NotFound() = %d, want -1", got)
	}
}

func TestSentinelIsSet(t *testing.T) {
	if Sentinel() == 0 {
		t.Error("Sentinel() is zero")
	}
}

func TestTimeout(t *testing.T) {
	if got := Timeout(); got != 10*time.Second {
		t.Errorf("Timeout() = %v, want 10s", got)
	}
}

func TestGraceIsNotNegative(t *testing.T) {
	if Grace() < 0 {
		t.Errorf("Grace() = %v, want >= 0", Grace())
	}
}

func TestPi2(t *testing.T) {
	if got := Pi2(); got != 6.28 {
		t.Errorf("Pi2() = %v, want 6.28", got)
	}
}

func TestEpsilonIsSmall(t *testing.T) {
	if Epsilon() >= 1 {
		t.Errorf("Epsilon() = %v, want < 1", Epsilon())
	}
}

func TestMiddle(t *testing.T) {
	if got := Middle(); got != 3 {
		t.Errorf("Middle() = %d, want 3", got)
	}
}

func TestRetries(t *testing.T) {
	if got := Retries(); got != 5 {
		t.Errorf("Retries() = %d, want 5", got)
	}
}

func TestSlackIsNotNegative(t *testing.T) {
	if Slack() < 0 {
		t.Errorf("Slack() = %d, want >= 0", Slack())
	}
}

func TestBuffer(t *testing.T) {
	if got := Buffer(); got != 8 {
		t.Errorf("Buffer() = %d, want 8", got)
	}
}

func TestSpareIsNotNegative(t *testing.T) {
	if Spare() < 0 {
		t.Errorf("Spare() = %d, want >= 0", Spare())
	}
}
