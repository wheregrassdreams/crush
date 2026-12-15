package model

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/crush/internal/ui/anim"
)

// animTickMsg is one frame of the shared animation clock. gen is the clock
// generation the tick was armed for.
type animTickMsg struct{ gen uint64 }

// animClockLostAfter is how long an armed clock may go without its tick
// arriving before ensure assumes the command was lost and arms a new one.
// Generous enough that a slow frame never trips it.
const animClockLostAfter = 2 * time.Second

// chromeTickInterval is the cadence used while only low-frequency chrome
// timers (job and subagent elapsed labels, an open Job Output dialog) are
// live and no transcript spinner needs frames. The spinner interval is used
// whenever a live spinner is visible; chrome timers ride along on those
// frames and only invalidate the frame cache when their displayed second
// changes.
const chromeTickInterval = time.Second

// animClock drives every spinner in the UI, in the transcript or the chrome,
// and every live elapsed timer shown in the chrome. There is at most one tick
// outstanding: a tick carrying an older generation belongs to a superseded
// clock and is ignored, so a delayed tick can never run alongside its
// replacement. The zero value is a stopped, unfrozen clock.
type animClock struct {
	// frozen keeps ghost transcript spinners still: a reloaded session whose
	// agent is idle may hold an assistant message that never got a Finish
	// part. It never suppresses chrome timers.
	frozen bool

	running bool
	// spinArmed records whether the outstanding tick uses the fast spinner
	// cadence. ensure re-arms when the cadence changes (for example when a
	// spinner appears while only a slow chrome timer was ticking).
	spinArmed bool
	gen       uint64
	armedAt   time.Time
	// now is an injectable clock for tests (nil == real time).
	now func() time.Time
}

// ensure arms the clock when a visible transcript spinner or a live chrome
// timer needs ticks. The clock has one tick chain: the fast spinner interval
// wins while a spinner is needed, otherwise slow chrome ticks are used.
func (c *animClock) ensure(spinner, chrome bool) tea.Cmd {
	wantSpin := spinner && !c.frozen
	wantChrome := chrome
	if !wantSpin && !wantChrome {
		c.stop()
		return nil
	}
	now := c.clock()
	if c.running && c.spinArmed == wantSpin && now.Sub(c.armedAt) < animClockLostAfter {
		return nil
	}
	c.running = true
	c.spinArmed = wantSpin
	c.armedAt = now
	c.gen++
	gen := c.gen
	interval := chromeTickInterval
	if wantSpin {
		interval = anim.FrameInterval()
	}
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return animTickMsg{gen: gen}
	})
}

// accept consumes a tick, reporting whether it belongs to the live clock.
// Either way the tick is spent, so the clock stays stopped until ensure.
func (c *animClock) accept(msg animTickMsg) bool {
	if msg.gen != c.gen {
		return false
	}
	c.running = false
	return true
}

// stop disarms the clock and invalidates any tick already in flight.
func (c *animClock) stop() {
	c.spinArmed = false
	if !c.running {
		return
	}
	c.running = false
	c.gen++
}

func (c *animClock) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
