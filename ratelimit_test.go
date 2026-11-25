package ratelimit

import (
	"errors"
	"testing"
	"time"
)

func TestLimitValidate(t *testing.T) {
	cases := []struct {
		limit Limit
		ok    bool
	}{
		{PerSecond(10), true},
		{PerMinute(100).WithBurst(20), true},
		{Limit{Rate: 5, Period: time.Second}, true},
		{Limit{Rate: 0, Period: time.Second}, false},
		{Limit{Rate: 5}, false},
		{Limit{Rate: 5, Period: time.Second, Burst: -1}, false},
	}
	for _, c := range cases {
		err := c.limit.Validate()
		if c.ok && err != nil {
			t.Errorf("%s: unexpected error %v", c.limit, err)
		}
		if !c.ok && !errors.Is(err, ErrInvalidLimit) {
			t.Errorf("%s: want ErrInvalidLimit, got %v", c.limit, err)
		}
	}
}

func TestLimitInterval(t *testing.T) {
	if got := PerMinute(60).Interval(); got != time.Second {
		t.Fatalf("PerMinute(60).Interval() = %s, want 1s", got)
	}
	if got := (Limit{Rate: 10, Period: time.Second}).BurstOrRate(); got != 10 {
		t.Fatalf("BurstOrRate() = %d, want 10", got)
	}
}
