package questviammodule

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"time"

	"go.viam.com/rdk/logging"
)

// A Quest goes to sleep a few seconds after it is taken off, which stops the
// controller stream. To teleoperate with the headset sitting on a desk, it has to
// be told it is being worn. Doing that all the time keeps it from ever sleeping,
// and an awake headset can use more power than a USB port supplies, so this only
// holds it awake while the controllers are in use and lets it sleep again after
// they have been idle for a while.

const (
	// DefaultHeadsetSleepAfterIdle is how long the controllers can be idle before
	// the headset is allowed to sleep again.
	DefaultHeadsetSleepAfterIdle = 5 * time.Minute

	headsetKeepAwakeInterval = 3 * time.Second

	// The broadcasts Meta's power manager listens for: the first makes the headset
	// behave as if it is being worn, the second gives control back to its sensor.
	headsetActAsWornBroadcast     = "com.oculus.vrpowermanager.prox_close"
	headsetUseWearSensorBroadcast = "com.oculus.vrpowermanager.automation_disable"

	// What counts as someone using a controller. A controller resting on a desk
	// still reports small pose changes, so movement has to be clearly larger.
	controllerMovedMeters   = 0.02
	controllerAnalogPressed = 0.1
	controllerStickMoved    = 0.2
)

// Keep-awake states reported in status as "headset_keep_awake".
const (
	headsetKeepAwakeOff       = "off"
	headsetKeepAwakeHolding   = "holding the headset awake"
	headsetKeepAwakeReleased  = "headset may sleep: controllers idle"
	headsetKeepAwakeNoHeadset = "no headset reachable over adb"
)

var errNoHeadsetOverAdb = errors.New(headsetKeepAwakeNoHeadset)

// headsetKeepAwake holds the headset awake while the controllers are in use.
type headsetKeepAwake struct {
	logger    logging.Logger
	run       adbRunner
	idleAfter time.Duration
	now       func() time.Time

	cancel context.CancelFunc
	done   chan struct{}
	// streamResumed wakes the loop as soon as frames start again, because a
	// headset woken by its power button only stays awake for a few seconds.
	streamResumed chan struct{}

	mu            sync.Mutex
	holding       bool
	state         string
	lastActivity  time.Time
	lastFrameAt   time.Time
	resumePending bool
	restingPos    map[string][3]float64
}

func newHeadsetKeepAwake(run adbRunner, idleAfter time.Duration, logger logging.Logger) *headsetKeepAwake {
	if idleAfter <= 0 {
		idleAfter = DefaultHeadsetSleepAfterIdle
	}
	return &headsetKeepAwake{
		logger:        logger,
		run:           run,
		idleAfter:     idleAfter,
		now:           time.Now,
		streamResumed: make(chan struct{}, 1),
		state:         headsetKeepAwakeReleased,
		restingPos:    map[string][3]float64{},
	}
}

func (k *headsetKeepAwake) start() {
	ctx, cancel := context.WithCancel(context.Background())
	k.cancel = cancel
	k.done = make(chan struct{})
	go func() {
		defer close(k.done)
		ticker := time.NewTicker(headsetKeepAwakeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-k.streamResumed:
			}
			k.tick(ctx)
		}
	}()
}

// close stops the loop and gives the headset back to its wear sensor.
func (k *headsetKeepAwake) close() {
	if k.cancel != nil {
		k.cancel()
		<-k.done
	}
	k.mu.Lock()
	holding := k.holding
	k.mu.Unlock()
	if holding {
		ctx, cancel := context.WithTimeout(context.Background(), 2*adbCommandTimeout)
		defer cancel()
		if err := k.release(ctx); err != nil {
			k.logger.Warnf("could not let the headset sleep again: %v", err)
		}
	}
}

func (k *headsetKeepAwake) status() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state
}

// observe is called for every frame from the Quest app, so it only records
// whether a controller is being used. An empty frame means the stream went stale.
func (k *headsetKeepAwake) observe(frame Frame) {
	now := k.now()
	k.mu.Lock()
	defer k.mu.Unlock()
	if frame == (Frame{}) {
		k.lastFrameAt = time.Time{}
		return
	}
	resumed := k.lastFrameAt.IsZero()
	k.lastFrameAt = now
	if resumed {
		// The headset just woke up or was just put on: someone is there.
		k.lastActivity = now
		k.resumePending = true
		select {
		case k.streamResumed <- struct{}{}:
		default:
		}
	}
	for _, hand := range []string{LeftBody, RightBody} {
		if k.controllerInUse(hand, frame.Hand(hand)) {
			k.lastActivity = now
		}
	}
}

// controllerInUse reports whether a controller is being pressed or moved.
// Callers hold k.mu.
func (k *headsetKeepAwake) controllerInUse(hand string, state HandState) bool {
	if !state.Tracked {
		return false
	}
	pressed := state.Grip > controllerAnalogPressed || state.Trigger > controllerAnalogPressed ||
		state.AX || state.BY || state.Menu ||
		math.Abs(state.Stick[0]) > controllerStickMoved || math.Abs(state.Stick[1]) > controllerStickMoved
	resting, known := k.restingPos[hand]
	moved := known && math.Sqrt(
		math.Pow(state.Pos[0]-resting[0], 2)+math.Pow(state.Pos[1]-resting[1], 2)+math.Pow(state.Pos[2]-resting[2], 2),
	) > controllerMovedMeters
	if !known || moved {
		k.restingPos[hand] = state.Pos
	}
	return pressed || moved
}

// tick holds the headset awake when the controllers are in use and lets it sleep
// once they have been idle for long enough.
func (k *headsetKeepAwake) tick(ctx context.Context) {
	now := k.now()
	k.mu.Lock()
	holding := k.holding
	resumed := k.resumePending
	k.resumePending = false
	idle := k.lastActivity.IsZero() || now.Sub(k.lastActivity) > k.idleAfter
	k.mu.Unlock()

	switch {
	case !idle && (!holding || resumed):
		// After the stream resumes the headset may have restarted and forgotten
		// the setting, so it is sent again even if it was already being held.
		if err := k.hold(ctx); err != nil {
			k.logger.Debugf("could not hold the headset awake: %v", err)
		}
	case idle && holding:
		if err := k.release(ctx); err != nil {
			k.logger.Debugf("could not let the headset sleep: %v", err)
		}
	}
}

// wake wakes a sleeping headset and holds it awake, for when nobody is near
// enough to press its power button.
func (k *headsetKeepAwake) wake(ctx context.Context) error {
	serial, err := k.headsetSerial(ctx)
	if err != nil {
		return err
	}
	if out, err := k.adb(ctx, "-s", serial, "shell", "input", "keyevent", "KEYCODE_WAKEUP"); err != nil {
		return errors.New("waking the headset: " + err.Error() + ": " + strings.TrimSpace(out))
	}
	k.mu.Lock()
	k.lastActivity = k.now()
	k.mu.Unlock()
	return k.hold(ctx)
}

// sleep lets the headset sleep now instead of waiting for the idle time.
func (k *headsetKeepAwake) sleep(ctx context.Context) error {
	k.mu.Lock()
	k.lastActivity = time.Time{}
	k.mu.Unlock()
	return k.release(ctx)
}

func (k *headsetKeepAwake) hold(ctx context.Context) error {
	if err := k.broadcast(ctx, headsetActAsWornBroadcast); err != nil {
		return err
	}
	k.setHolding(true, headsetKeepAwakeHolding)
	return nil
}

func (k *headsetKeepAwake) release(ctx context.Context) error {
	err := k.broadcast(ctx, headsetUseWearSensorBroadcast)
	// An unplugged headset cannot be told anything, and it forgets the setting
	// when it restarts, so stop counting it as held either way.
	k.setHolding(false, headsetKeepAwakeReleased)
	return err
}

func (k *headsetKeepAwake) setHolding(holding bool, state string) {
	k.mu.Lock()
	changed := k.state != state
	k.holding = holding
	k.state = state
	k.mu.Unlock()
	if changed {
		k.logger.Infof("headset keep-awake: %s", state)
	}
}

func (k *headsetKeepAwake) broadcast(ctx context.Context, action string) error {
	serial, err := k.headsetSerial(ctx)
	if err != nil {
		return err
	}
	out, err := k.adb(ctx, "-s", serial, "shell", "am", "broadcast", "-a", action)
	if err != nil {
		return errors.New("sending " + action + ": " + err.Error() + ": " + strings.TrimSpace(out))
	}
	return nil
}

func (k *headsetKeepAwake) headsetSerial(ctx context.Context) (string, error) {
	out, err := k.adb(ctx, "devices")
	if err != nil {
		return "", err
	}
	serial, _ := parseAdbDevices(out)
	if serial == "" {
		k.mu.Lock()
		k.state = headsetKeepAwakeNoHeadset
		k.mu.Unlock()
		return "", errNoHeadsetOverAdb
	}
	return serial, nil
}

func (k *headsetKeepAwake) adb(ctx context.Context, args ...string) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, adbCommandTimeout)
	defer cancel()
	return k.run(callCtx, args...)
}
