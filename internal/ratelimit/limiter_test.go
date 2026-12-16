package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterLockoutAndReset(t *testing.T) {
	lim := New(true, 3, 2*time.Minute)

	if blocked, _ := lim.Check("10.0.0.5"); blocked {
		t.Fatal("fresh IP should not be blocked")
	}

	if blocked, _ := lim.RecordFailure("10.0.0.5"); blocked {
		t.Fatal("1st failure should not block")
	}
	if blocked, _ := lim.RecordFailure("10.0.0.5"); blocked {
		t.Fatal("2nd failure should not block")
	}
	blocked, retryAfter := lim.RecordFailure("10.0.0.5")
	if !blocked || retryAfter <= 0 {
		t.Fatalf("3rd failure should block IP, got blocked=%v retry=%d", blocked, retryAfter)
	}

	if b, _ := lim.Check("10.0.0.5"); !b {
		t.Fatal("expected IP to remain blocked on Check")
	}
	if len(lim.Blocked()) != 1 {
		t.Fatalf("expected 1 blocked IP, got %d", len(lim.Blocked()))
	}

	lim.Unblock("10.0.0.5")
	if b, _ := lim.Check("10.0.0.5"); b {
		t.Fatal("expected IP to be unblocked")
	}

	lim.RecordFailure("10.0.0.6")
	lim.RecordFailure("10.0.0.6")
	lim.RecordSuccess("10.0.0.6")
	if b, _ := lim.RecordFailure("10.0.0.6"); b {
		t.Fatal("RecordSuccess should have cleared prior failures")
	}
}
