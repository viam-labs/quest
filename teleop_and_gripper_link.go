package quest

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"go.viam.com/rdk/logging"
)

// The link is the only place this module knows about teleoperation, and it is
// optional. It does no motion itself: it tells a teleop service (such as
// viam:teleop:clutch) when the grip is held, and tells a gripper how far the
// trigger is pulled. Everything about moving the arm stays in the teleop service.

const (
	// GripperModeOpenClose calls Grab when the trigger is pulled and Open when
	// it is let go.
	GripperModeOpenClose = "open_close"
	// GripperModeCommand sends gripper_command as a DoCommand, so the gripper
	// follows the trigger proportionally.
	GripperModeCommand = "command"

	defaultGripperRange = 850.0
	// How often the gripper is commanded at most, and how far the trigger has to
	// move (in percent) before a new command is sent.
	gripperCommandInterval = time.Second / 30
	gripperDeadbandPct     = 3.0
	// A refused start (usually "hand not tracked") is retried this many times
	// while the grip stays held, then dropped until the grip is squeezed again.
	startAttempts    = 5
	stopAttempts     = 10
	linkRetryBackoff = 100 * time.Millisecond
	linkCallTimeout  = 2 * time.Second
)

// TeleopLinkConfig is the optional teleop and gripper part of an input
// controller's attributes.
type TeleopLinkConfig struct {
	// TeleopService is a service that accepts {"command": "start"|"stop", "pair": ...}
	// DoCommands, such as viam:teleop:clutch. The grip starts and stops it.
	TeleopService string `json:"teleop_service,omitempty"`
	// TeleopPair is the pair name sent with start and stop. Defaults to the hand.
	TeleopPair string `json:"teleop_pair,omitempty"`

	// Gripper is driven by the trigger while the grip is held.
	Gripper string `json:"gripper,omitempty"`
	// GripperMode is "open_close" (default) or "command".
	GripperMode string `json:"gripper_mode,omitempty"`
	// GripperCommand is the DoCommand sent in "command" mode. The string "$steps"
	// is replaced by round(opening / 100 * gripper_range) and "$pct" by the
	// opening percentage, where 100 is fully open (trigger released).
	GripperCommand map[string]interface{} `json:"gripper_command,omitempty"`
	// GripperRange is the value of $steps when fully open. Defaults to 850.
	GripperRange float64 `json:"gripper_range,omitempty"`
	// GripperInvert flips the opening, for grippers whose largest value is closed.
	GripperInvert bool `json:"gripper_invert,omitempty"`
	// GripperRequiresGrip, true by default, only lets the trigger drive the
	// gripper while the grip is held. Set it to false to use the gripper at any
	// time; the arm still only moves while the grip is held.
	GripperRequiresGrip *bool `json:"gripper_requires_grip,omitempty"`
}

func (c TeleopLinkConfig) validate(path string) error {
	if c.TeleopPair != "" && c.TeleopService == "" {
		return fmt.Errorf("%s: teleop_pair needs teleop_service", path)
	}
	switch c.GripperMode {
	case "", GripperModeOpenClose:
		if c.GripperCommand != nil {
			return fmt.Errorf("%s: gripper_command needs gripper_mode %q", path, GripperModeCommand)
		}
	case GripperModeCommand:
		if len(c.GripperCommand) == 0 {
			return fmt.Errorf("%s: gripper_mode %q needs gripper_command", path, GripperModeCommand)
		}
	default:
		return fmt.Errorf("%s: gripper_mode must be %q or %q", path, GripperModeOpenClose, GripperModeCommand)
	}
	if c.Gripper == "" && (c.GripperMode != "" || c.GripperCommand != nil || c.GripperRange != 0 || c.GripperInvert ||
		c.GripperRequiresGrip != nil) {
		return fmt.Errorf("%s: gripper settings need gripper", path)
	}
	if c.GripperRange < 0 {
		return fmt.Errorf("%s: gripper_range cannot be negative", path)
	}
	return nil
}

func (c TeleopLinkConfig) gripperRequiresGrip() bool {
	return c.GripperRequiresGrip == nil || *c.GripperRequiresGrip
}

func (c TeleopLinkConfig) enabled() bool { return c.TeleopService != "" || c.Gripper != "" }

func (c TeleopLinkConfig) dependencies() []string {
	var deps []string
	if c.TeleopService != "" {
		deps = append(deps, c.TeleopService)
	}
	if c.Gripper != "" {
		deps = append(deps, c.Gripper)
	}
	return deps
}

// commandable is anything that takes a DoCommand: the teleop service, or a
// gripper in "command" mode.
type commandable interface {
	DoCommand(ctx context.Context, cmd map[string]interface{}) (map[string]interface{}, error)
}

// grabber is the part of a gripper used in "open_close" mode.
type grabber interface {
	commandable
	Open(ctx context.Context, extra map[string]interface{}) error
	Grab(ctx context.Context, extra map[string]interface{}) (bool, error)
}

// teleopLink forwards grip and trigger state from one controller. Calls are made
// from its own goroutine, so a slow teleop service or gripper never holds up the
// Quest's stream. Only the newest state is kept, and a stop is always delivered.
type teleopLink struct {
	logger  logging.Logger
	conf    TeleopLinkConfig
	pair    string
	teleop  commandable // nil when no teleop service is configured
	gripper grabber     // nil when no gripper is configured

	cancel    context.CancelFunc
	done      chan struct{}
	wake      chan struct{}
	closeOnce sync.Once

	mu sync.Mutex
	// What the controller wants.
	gripHeld   bool
	triggerPct float64 // 0 released, 100 fully pulled
	tracked    bool    // the controller is tracked and its data is fresh
	paused     bool    // a button action is moving the arm; hold teleop off
	// What has been sent.
	engaged         bool // start accepted and not yet stopped
	startAbandoned  bool // start kept being refused; wait for a new squeeze
	lastError       string
	lastOpeningPct  float64
	gripperSent     bool
	gripperGrabbing bool
	gripperCommands uint64
}

func newTeleopLink(conf TeleopLinkConfig, hand string, teleop commandable, gripper grabber, logger logging.Logger) *teleopLink {
	if conf.GripperMode == "" {
		conf.GripperMode = GripperModeOpenClose
	}
	if conf.GripperRange == 0 {
		conf.GripperRange = defaultGripperRange
	}
	pair := conf.TeleopPair
	if pair == "" {
		pair = hand
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &teleopLink{
		logger:  logger,
		conf:    conf,
		pair:    pair,
		teleop:  teleop,
		gripper: gripper,
		cancel:  cancel,
		done:    make(chan struct{}),
		wake:    make(chan struct{}, 1),
	}
	go l.run(ctx)
	return l
}

// update records the controller's latest grip and trigger state.
func (l *teleopLink) update(gripHeld bool, trigger float64) {
	l.updateWithTracking(gripHeld, trigger, true)
}

// updateWithTracking also records whether the controller is tracked. An
// untracked controller, or a stale stream, reports a released trigger that nobody
// released, so the gripper must not follow it.
func (l *teleopLink) updateWithTracking(gripHeld bool, trigger float64, tracked bool) {
	l.mu.Lock()
	changed := gripHeld != l.gripHeld
	l.gripHeld = gripHeld
	l.tracked = tracked
	l.triggerPct = math.Max(0, math.Min(1, trigger)) * 100
	if !gripHeld {
		l.startAbandoned = false
	}
	l.mu.Unlock()
	if changed {
		select {
		case l.wake <- struct{}{}:
		default:
		}
	}
}

// setPaused holds teleop off (stopping it if engaged) while a button action moves
// the arm, and lets it start again afterwards if the grip is still held.
func (l *teleopLink) setPaused(paused bool) {
	l.mu.Lock()
	l.paused = paused
	l.mu.Unlock()
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *teleopLink) status() map[string]interface{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	status := map[string]interface{}{}
	if l.teleop != nil {
		status["teleop_pair"] = l.pair
		status["teleop_engaged"] = l.engaged
	}
	if l.gripper != nil {
		status["gripper_commands_sent"] = float64(l.gripperCommands)
		if l.gripperSent {
			status["gripper_opening_pct"] = l.lastOpeningPct
		}
	}
	if l.lastError != "" {
		status["link_last_error"] = l.lastError
	}
	return status
}

// close stops the worker and, if teleop is engaged, sends a final stop.
func (l *teleopLink) close() {
	l.closeOnce.Do(l.closeNow)
}

func (l *teleopLink) closeNow() {
	l.cancel()
	<-l.done
	l.mu.Lock()
	engaged := l.engaged
	l.mu.Unlock()
	if engaged && l.teleop != nil {
		ctx, cancel := context.WithTimeout(context.Background(), linkCallTimeout)
		defer cancel()
		if _, err := l.teleop.DoCommand(ctx, l.teleopCommand("stop")); err != nil {
			l.logger.Warnf("stopping teleop pair %q on close: %v", l.pair, err)
		}
	}
}

func (l *teleopLink) run(ctx context.Context) {
	defer close(l.done)
	ticker := time.NewTicker(gripperCommandInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-ticker.C:
		}
		l.syncTeleop(ctx)
		l.syncGripper(ctx)
	}
}

func (l *teleopLink) teleopCommand(command string) map[string]interface{} {
	return map[string]interface{}{"command": command, "pair": l.pair}
}

// syncTeleop sends start or stop when the grip state differs from what the
// teleop service was last told.
func (l *teleopLink) syncTeleop(ctx context.Context) {
	if l.teleop == nil {
		l.mu.Lock()
		l.engaged = l.gripHeld
		l.mu.Unlock()
		return
	}
	l.mu.Lock()
	wantEngaged, engaged, abandoned := l.gripHeld && !l.paused, l.engaged, l.startAbandoned
	l.mu.Unlock()
	if wantEngaged == engaged || (wantEngaged && abandoned) {
		return
	}

	command, attempts := "stop", stopAttempts
	if wantEngaged {
		command, attempts = "start", startAttempts
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(linkRetryBackoff):
			}
		}
		// A start is not worth sending once the grip has been let go.
		l.mu.Lock()
		stillWanted := (l.gripHeld && !l.paused) == wantEngaged
		l.mu.Unlock()
		if !stillWanted {
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, linkCallTimeout)
		_, err = l.teleop.DoCommand(callCtx, l.teleopCommand(command))
		cancel()
		if err == nil {
			break
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.lastError = fmt.Sprintf("%s pair %q: %v", command, l.pair, err)
		if wantEngaged {
			l.startAbandoned = true
			l.logger.Warnf("teleop start for pair %q kept failing, squeeze the grip again to retry: %v", l.pair, err)
		} else {
			// Treat the pair as stopped so the next squeeze sends a fresh start,
			// and say so loudly: the teleop service may still be running.
			l.engaged = false
			l.logger.Errorf("teleop stop for pair %q failed after %d attempts: %v", l.pair, attempts, err)
		}
		return
	}
	l.engaged = wantEngaged
	l.lastError = ""
	l.logger.Debugf("teleop %s sent for pair %q", command, l.pair)
}

// syncGripper commands the gripper from the trigger. By default that is only while
// the grip is held (and, with a teleop service, only while it is engaged), so the
// gripper is covered by the same deadman's switch as the arm. With
// gripper_requires_grip false it follows the trigger whenever the controller is
// tracked, and holds its last position when tracking or the stream is lost.
func (l *teleopLink) syncGripper(ctx context.Context) {
	if l.gripper == nil {
		return
	}
	l.mu.Lock()
	active := l.gripHeld && l.engaged
	if !l.conf.gripperRequiresGrip() {
		active = l.tracked
	}
	triggerPct := l.triggerPct
	sent, lastOpening, grabbing := l.gripperSent, l.lastOpeningPct, l.gripperGrabbing
	l.mu.Unlock()
	if !active {
		return
	}

	openingPct := 100 - triggerPct
	if l.conf.GripperInvert {
		openingPct = triggerPct
	}

	var err error
	callCtx, cancel := context.WithTimeout(ctx, linkCallTimeout)
	defer cancel()
	switch l.conf.GripperMode {
	case GripperModeCommand:
		if sent && math.Abs(openingPct-lastOpening) < gripperDeadbandPct {
			return
		}
		steps := math.Round(openingPct / 100 * l.conf.GripperRange)
		_, err = l.gripper.DoCommand(callCtx, substituteGripperTokens(l.conf.GripperCommand, steps, openingPct).(map[string]interface{}))
	default:
		wantGrab := triggerPct > pressThreshold*100 || (grabbing && triggerPct > releaseThreshold*100)
		if sent && wantGrab == grabbing {
			return
		}
		if wantGrab {
			_, err = l.gripper.Grab(callCtx, nil)
		} else {
			err = l.gripper.Open(callCtx, nil)
		}
		grabbing = wantGrab
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.lastError = fmt.Sprintf("gripper: %v", err)
		l.logger.Warnf("commanding the gripper: %v", err)
		return
	}
	l.gripperSent = true
	l.lastOpeningPct = openingPct
	l.gripperGrabbing = grabbing
	l.gripperCommands++
}

// substituteGripperTokens copies a DoCommand template, replacing the strings
// "$steps" and "$pct" with numbers.
func substituteGripperTokens(value interface{}, steps, pct float64) interface{} {
	switch v := value.(type) {
	case string:
		switch v {
		case "$steps":
			return steps
		case "$pct":
			return pct
		}
		return v
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, item := range v {
			out[key] = substituteGripperTokens(item, steps, pct)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, item := range v {
			out[i] = substituteGripperTokens(item, steps, pct)
		}
		return out
	default:
		return v
	}
}
