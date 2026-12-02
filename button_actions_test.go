package quest

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/utils"
)

// fakeSwitch records SetPosition calls and, when gated, blocks until released.
type fakeSwitch struct {
	mu        sync.Mutex
	positions []uint32
	gate      chan struct{}
}

func (f *fakeSwitch) SetPosition(ctx context.Context, position uint32, _ map[string]interface{}) error {
	f.mu.Lock()
	f.positions = append(f.positions, position)
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeSwitch) calls() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32(nil), f.positions...)
}

func buttonTestController(t *testing.T, sw *fakeSwitch, link *teleopLink) *controllerInput {
	t.Helper()
	stream, _ := testStream(t, time.Second)
	c := newControllerInputFromStream(input.Named("quest-right"), RightBody, stream, nil, link, logging.NewTestLogger(t))
	c.setButtonActions(newButtonActions([]boundButtonAction{
		{button: ButtonSouth, switchName: "arm-right-reset", position: 2, target: sw},
	}, link, logging.NewTestLogger(t)))
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func press(c *controllerInput, south, grip bool) {
	g := 0.0
	if grip {
		g = 1
	}
	c.handleFrame(Frame{Right: HandState{Tracked: true, AX: south, Grip: g}})
}

func TestButtonActionSetsTheSwitch(t *testing.T) {
	sw := &fakeSwitch{}
	c := buttonTestController(t, sw, nil)

	press(c, true, false)
	waitFor(t, "the switch to be set", func() bool { return len(sw.calls()) == 1 })
	if got := sw.calls()[0]; got != 2 {
		t.Fatalf("position %d, want 2", got)
	}
	// Holding the button does not repeat the action; only a new press does.
	press(c, true, false)
	press(c, false, false)
	press(c, true, false)
	waitFor(t, "the second press", func() bool { return len(sw.calls()) == 2 })

	waitFor(t, "the run count", func() bool {
		status, _ := c.Status(context.Background())
		return status["button_actions_run"] == float64(2) && status["button_action_running"] == ""
	})
}

func TestButtonActionIgnoredWhileGripHeld(t *testing.T) {
	sw := &fakeSwitch{}
	c := buttonTestController(t, sw, nil)
	press(c, true, true)
	time.Sleep(50 * time.Millisecond)
	if calls := sw.calls(); len(calls) != 0 {
		t.Fatalf("switch set %v while the grip was held", calls)
	}
}

func TestButtonActionIgnoredWhileOneIsRunning(t *testing.T) {
	sw := &fakeSwitch{gate: make(chan struct{})}
	c := buttonTestController(t, sw, nil)
	press(c, true, false)
	waitFor(t, "the first action to start", func() bool { return len(sw.calls()) == 1 })
	press(c, false, false)
	press(c, true, false)
	time.Sleep(50 * time.Millisecond)
	if calls := sw.calls(); len(calls) != 1 {
		t.Fatalf("switch set %d times while the first move was running, want 1", len(calls))
	}
	close(sw.gate)
}

func TestButtonActionHoldsTeleopOffUntilDone(t *testing.T) {
	teleop := &fakeTeleop{}
	link := newTeleopLink(TeleopLinkConfig{TeleopService: "clutch"}, RightBody, teleop, nil, logging.NewTestLogger(t))
	sw := &fakeSwitch{gate: make(chan struct{})}
	c := buttonTestController(t, sw, link)

	press(c, true, false)
	waitFor(t, "the action to start", func() bool { return len(sw.calls()) == 1 })

	// Squeezing the grip during the move must not start teleop yet.
	press(c, false, true)
	time.Sleep(100 * time.Millisecond)
	if got := teleop.list(); len(got) != 0 {
		t.Fatalf("teleop got %v during the move", got)
	}

	close(sw.gate)
	waitForList(t, "teleop to start after the move", teleop.list, "start:right")
}

func TestButtonActionConfig(t *testing.T) {
	conf, err := resource.TransformAttributeMap[*ControllerInputConfig](utils.AttributeMap{
		"hand": "right",
		"button_actions": map[string]interface{}{
			"south": map[string]interface{}{"switch": "arm-right-reset", "position": 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := conf.ButtonActions[ButtonSouth]; got.Switch != "arm-right-reset" || got.Position != 2 {
		t.Fatalf("decoded %+v", conf.ButtonActions)
	}
	deps, _, err := conf.Validate("x")
	if err != nil || len(deps) != 1 || deps[0] != "arm-right-reset" {
		t.Fatalf("deps %v, err %v", deps, err)
	}
	for name, bad := range map[string]map[string]ButtonAction{
		"unknown button": {"a": {Switch: "s", Position: 2}},
		"no switch":      {ButtonNorth: {Position: 2}},
	} {
		c := &ControllerInputConfig{Hand: RightBody, ButtonActions: bad}
		if _, _, err := c.Validate("x"); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
