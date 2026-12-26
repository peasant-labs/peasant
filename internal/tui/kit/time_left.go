package kit

import (
	"math"
	"time"
)

const (
	// A figure needs both: a while to measure in, and a tenth of the work
	// done. Work so long that a tenth of it takes minutes needs only the time.
	timeLeftSettle     = 5 * time.Second
	timeLeftLongSettle = 20 * time.Second
	timeLeftShare      = 10
	// timeLeftFollow is how slowly the finish moves toward a new estimate.
	timeLeftFollow = 4 * time.Second
	// Work without progress for this long, and for this many times its usual
	// gap, has no figure until it moves again.
	timeLeftStall     = 10 * time.Second
	timeLeftStallGaps = 3
)

// TimeLeft is how long counted work still takes, for a person to read. It says
// nothing until there is enough to judge by. From then on it moves in steps: work
// finishes in bursts, and a figure that follows each burst jumps.
//
// The caller observes the count at non-decreasing times.
type TimeLeft struct {
	began, last, moved time.Time
	first, done        int
	finish             time.Time
	shown              time.Duration
}

// Observe records done of total at one time and returns the time left, or false
// when there is no figure to show.
func (t *TimeLeft) Observe(at time.Time, done, total int) (time.Duration, bool) {
	if t.began.IsZero() || done < t.done {
		*t = TimeLeft{began: at, last: at, moved: at, first: done, done: done}
	}
	if done > t.done {
		t.done, t.moved = done, at
	}
	since := at.Sub(t.last)
	t.last = at
	counted, spent := done-t.first, at.Sub(t.began)
	if counted <= 0 || done >= total {
		return 0, false
	}
	// An item takes this long. The next one is due that long after the last, and
	// from then on it holds up the ones behind it.
	each, idle := float64(t.moved.Sub(t.began))/float64(counted), at.Sub(t.moved)
	if idle > max(timeLeftStall, time.Duration(timeLeftStallGaps*each)) {
		t.finish = time.Time{}
		return 0, false
	}
	estimate := t.moved.Add(time.Duration(max(float64(idle), each) + each*float64(total-done-1)))
	if t.finish.IsZero() {
		if spent < timeLeftSettle || spent < timeLeftLongSettle && counted*timeLeftShare < total-t.first {
			return 0, false
		}
		t.finish = estimate
		t.shown = roundTimeLeft(estimate.Sub(at))
		return t.shown, true
	}
	follow := 1 - math.Exp(-since.Seconds()/timeLeftFollow.Seconds())
	t.finish = t.finish.Add(time.Duration(follow * float64(estimate.Sub(t.finish))))
	left := max(t.finish.Sub(at), 0)
	if (left - t.shown).Abs() >= timeLeftStep(left) {
		t.shown = roundTimeLeft(left)
	}
	return t.shown, true
}

func timeLeftStep(left time.Duration) time.Duration {
	switch {
	case left < time.Minute:
		return 5 * time.Second
	case left < 5*time.Minute:
		return 10 * time.Second
	}
	return time.Minute
}

func roundTimeLeft(left time.Duration) time.Duration { return left.Round(timeLeftStep(left)) }
