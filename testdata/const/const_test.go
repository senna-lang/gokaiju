package constexpr

import "testing"

func TestSecondsPerHour(t *testing.T) {
	if got := SecondsPerHour(); got != 3600 {
		t.Errorf("SecondsPerHour() = %d, want 3600", got)
	}
}

func TestTimeoutIsNotNegative(t *testing.T) {
	if Timeout() < 0 {
		t.Errorf("Timeout() = %d, want >= 0", Timeout())
	}
}
