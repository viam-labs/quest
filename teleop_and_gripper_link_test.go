package questviammodule

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/logging"
)

// fakeTeleop records the commands a teleop service receives and can refuse starts.
type fakeTeleop struct {
	mu           sync.Mutex
	commands     []string
	refuseStarts int
}

func (f *fakeTeleop) DoCommand(_ context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := fmt.Sprintf("%v:%v", cmd["command"], cmd["pair"])
	if cmd["command"] == "start" && f.refuseStarts > 0 {
		f.refuseStarts--
		f.commands = append(f.commands, entry+":refused")
		return nil, errors.New("hand is not tracked")
	}
	f.commands = append(f.commands, entry)
	return map[string]interface{}{}, nil
}

func (f *fakeTeleop) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

// fakeGripper records Open, Grab and DoCommand calls.
type fakeGripper struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeGripper) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeGripper) Open(context.Context, map[string]interface{}) error {
	f.record("open")
	return nil
}

func (f *fakeGripper) Grab(context.Context, map[string]interface{}) (bool, error) {
	f.record("grab")
	return true, nil
}

func (f *fakeGripper) DoCommand(_ context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
	f.record(fmt.Sprintf("set=%v", cmd["set"]))
	return nil, nil
}

func (f *fakeGripper) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func waitForList(t *testing.T, what string, get func() []string, want ...string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !equal(get(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: got %v, want %v", what, get(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLinkGripStartsAndStopsTeleop(t *testing.T) {
	teleop := &fakeTeleop{}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	defer link.close()

	link.update(true, 0)
	waitForList(t, "after squeeze", teleop.list, "start:right")
	// Holding the grip must not send start again.
	link.update(true, 0)
	time.Sleep(100 * time.Millisecond)
	waitForList(t, "while held", teleop.list, "start:right")

	link.update(false, 0)
	waitForList(t, "after release", teleop.list, "start:right", "stop:right")
}

func TestLinkUsesConfiguredPairName(t *testing.T) {
	teleop := &fakeTeleop{}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop", TeleopPair: "main"}, LeftBody, teleop, nil, logging.NewTestLogger(t))
	defer link.close()
	link.update(true, 0)
	waitForList(t, "pair name", teleop.list, "start:main")
}

func TestLinkRetriesARefusedStart(t *testing.T) {
	teleop := &fakeTeleop{refuseStarts: 2}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	defer link.close()
	link.update(true, 0)
	waitForList(t, "retries", teleop.list, "start:right:refused", "start:right:refused", "start:right")
}

func TestLinkGivesUpUntilResqueezed(t *testing.T) {
	teleop := &fakeTeleop{refuseStarts: startAttempts}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	defer link.close()

	link.update(true, 0)
	refused := make([]string, startAttempts)
	for i := range refused {
		refused[i] = "start:right:refused"
	}
	waitForList(t, "all attempts refused", teleop.list, refused...)
	// Still held: no more attempts, and no stop for a start that never happened.
	time.Sleep(250 * time.Millisecond)
	waitForList(t, "abandoned", teleop.list, refused...)
	link.update(false, 0)
	time.Sleep(100 * time.Millisecond)
	waitForList(t, "release after abandoned start", teleop.list, refused...)

	// A new squeeze tries again.
	link.update(true, 0)
	waitForList(t, "resqueeze", teleop.list, append(refused, "start:right")...)
}

func TestLinkCloseStopsAnEngagedPair(t *testing.T) {
	teleop := &fakeTeleop{}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	link.update(true, 0)
	waitForList(t, "start", teleop.list, "start:right")
	link.close()
	link.close() // idempotent
	waitForList(t, "stop on close", teleop.list, "start:right", "stop:right")
}

func TestLinkGripperOpenCloseOnlyWhileGripHeld(t *testing.T) {
	gripper := &fakeGripper{}
	link := newTeleopLink(TeleopLinkConfig{Gripper: "gripper"}, RightBody, &fakeTeleop{}, gripper, logging.NewTestLogger(t))
	defer link.close()

	// Trigger pulled without the grip: nothing happens.
	link.update(false, 1)
	time.Sleep(150 * time.Millisecond)
	waitForList(t, "grip not held", gripper.list)

	link.update(true, 1)
	waitForList(t, "pulled", gripper.list, "grab")
	link.update(true, 0.5) // inside the hysteresis band: no change
	time.Sleep(150 * time.Millisecond)
	waitForList(t, "half", gripper.list, "grab")
	link.update(true, 0)
	waitForList(t, "released", gripper.list, "grab", "open")
}

func TestLinkGripperCommandModeFollowsTrigger(t *testing.T) {
	for _, tc := range []struct {
		name   string
		invert bool
		rng    float64
		want   []string
	}{
		{"opening shrinks as the trigger is pulled", false, 850, []string{"set=850", "set=425", "set=0"}},
		{"inverted for grippers whose largest value is closed", true, 255, []string{"set=0", "set=128", "set=255"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gripper := &fakeGripper{}
			link := newTeleopLink(TeleopLinkConfig{
				Gripper: "gripper", GripperMode: GripperModeCommand,
				GripperCommand: map[string]interface{}{"set": "$steps"},
				GripperRange:   tc.rng, GripperInvert: tc.invert,
			}, RightBody, nil, gripper, logging.NewTestLogger(t))
			defer link.close()

			link.update(true, 0)
			waitForList(t, "released", gripper.list, tc.want[:1]...)
			link.update(true, 0.01) // inside the deadband
			time.Sleep(120 * time.Millisecond)
			waitForList(t, "deadband", gripper.list, tc.want[:1]...)
			link.update(true, 0.5)
			waitForList(t, "half", gripper.list, tc.want[:2]...)
			link.update(true, 1)
			waitForList(t, "full", gripper.list, tc.want...)
		})
	}
}

func TestLinkGripperWithoutGripFollowsTriggerOnlyWhileTracked(t *testing.T) {
	gripper := &fakeGripper{}
	teleop := &fakeTeleop{}
	notRequired := false
	link := newTeleopLink(TeleopLinkConfig{
		TeleopService: "teleop", Gripper: "gripper", GripperMode: GripperModeCommand,
		GripperCommand: map[string]interface{}{"set": "$steps"}, GripperRange: 850,
		GripperRequiresGrip: &notRequired,
	}, RightBody, teleop, gripper, logging.NewTestLogger(t))
	defer link.close()

	// Grip not held, controller tracked: the trigger drives the gripper anyway.
	link.updateWithTracking(false, 0, true)
	waitForList(t, "open without grip", gripper.list, "set=850")
	link.updateWithTracking(false, 1, true)
	waitForList(t, "closed without grip", gripper.list, "set=850", "set=0")

	// Tracking lost (or the stream went stale): the trigger reads 0, but the
	// gripper must hold what it has, not open and drop it.
	link.updateWithTracking(false, 0, false)
	time.Sleep(150 * time.Millisecond)
	waitForList(t, "held while untracked", gripper.list, "set=850", "set=0")

	// Tracked again with the trigger released: now it opens.
	link.updateWithTracking(false, 0, true)
	waitForList(t, "open when tracked again", gripper.list, "set=850", "set=0", "set=850")

	// The arm was never started, because the grip was never held.
	if commands := teleop.list(); len(commands) != 0 {
		t.Fatalf("teleop received %v without the grip", commands)
	}
}

func TestLinkConfigValidation(t *testing.T) {
	for name, conf := range map[string]TeleopLinkConfig{
		"pair without service":             {TeleopPair: "right"},
		"unknown mode":                     {Gripper: "g", GripperMode: "squeeze"},
		"command mode without a command":   {Gripper: "g", GripperMode: GripperModeCommand},
		"command without command mode":     {Gripper: "g", GripperCommand: map[string]interface{}{"set": "$steps"}},
		"gripper settings without gripper": {GripperRange: 255},
		"grip requirement without gripper": {GripperRequiresGrip: new(bool)},
	} {
		if err := conf.validate("x"); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
	conf := &ControllerInputConfig{Hand: "left", TeleopLinkConfig: TeleopLinkConfig{TeleopService: "teleop-clutch", Gripper: "left-gripper"}}
	deps, _, err := conf.Validate("x")
	if err != nil || !equal(deps, []string{"teleop-clutch", "left-gripper"}) {
		t.Errorf("deps = %v, err = %v", deps, err)
	}
}

// A stale stream must release the grip and so stop teleop, end to end.
func TestInputControllerStopsTeleopWhenStreamGoesStale(t *testing.T) {
	stream, send := testStream(t, 40*time.Millisecond)
	teleop := &fakeTeleop{}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "teleop"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	controller := newControllerInputFromStream(input.Named("quest-right"), RightBody, stream, nil, link, logging.NewTestLogger(t))
	defer controller.Close(context.Background())

	send(rightTrackedLine) // grip is 1.0 in this frame
	waitForList(t, "start from the grip", teleop.list, "start:right")
	// No further frames: the watchdog releases the grip.
	waitForList(t, "stop after going stale", teleop.list, "start:right", "stop:right")
}
