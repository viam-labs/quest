package questviammodule

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/utils"
)

// keepAwakeTest drives a headsetKeepAwake with a fake adb and a clock the test moves.
type keepAwakeTest struct {
	t     *testing.T
	adb   *fakeAdb
	clock time.Time
	keep  *headsetKeepAwake
}

func newKeepAwakeTest(t *testing.T) *keepAwakeTest {
	t.Helper()
	test := &keepAwakeTest{t: t, adb: &fakeAdb{devices: "QUEST1\tdevice\n"}, clock: time.Now()}
	test.keep = newHeadsetKeepAwake(test.adb.run, 5*time.Minute, logging.NewTestLogger(t))
	test.keep.now = func() time.Time { return test.clock }
	return test
}

// broadcasts ticks once and returns the broadcasts that were sent.
func (k *keepAwakeTest) broadcasts() []string {
	k.t.Helper()
	k.keep.tick(context.Background())
	var sent []string
	for _, command := range k.adb.ran() {
		if strings.Contains(command, "am broadcast") {
			sent = append(sent, command[strings.LastIndex(command, ".")+1:])
		}
	}
	return sent
}

func restingFrame() Frame {
	hand := HandState{Tracked: true, Pos: [3]float64{0.2, 1.0, -0.3}, Quat: [4]float64{0, 0, 0, 1}}
	return Frame{TMs: 1, Left: hand, Right: hand}
}

func TestKeepAwakeHoldsWhenTheStreamStartsAndReleasesWhenIdle(t *testing.T) {
	test := newKeepAwakeTest(t)
	if sent := test.broadcasts(); len(sent) != 0 {
		t.Fatalf("sent %v before any frame arrived", sent)
	}

	test.keep.observe(restingFrame())
	if sent := test.broadcasts(); !equal(sent, []string{"prox_close"}) {
		t.Fatalf("sent %v when the stream started, want prox_close", sent)
	}
	if test.keep.status() != headsetKeepAwakeHolding {
		t.Fatalf("status %q", test.keep.status())
	}

	// Controllers resting on the desk, with a little tracking jitter.
	jitter := restingFrame()
	jitter.Right.Pos[0] += 0.004
	test.clock = test.clock.Add(4 * time.Minute)
	test.keep.observe(jitter)
	if sent := test.broadcasts(); len(sent) != 0 {
		t.Fatalf("sent %v while still within the idle time", sent)
	}
	test.clock = test.clock.Add(2 * time.Minute)
	test.keep.observe(jitter)
	if sent := test.broadcasts(); !equal(sent, []string{"automation_disable"}) {
		t.Fatalf("sent %v after the idle time, want automation_disable", sent)
	}
	if test.keep.status() != headsetKeepAwakeReleased {
		t.Fatalf("status %q", test.keep.status())
	}
}

func TestKeepAwakeTreatsPressesAndMovementAsUse(t *testing.T) {
	for name, change := range map[string]func(*Frame){
		"grip squeezed":  func(f *Frame) { f.Right.Grip = 0.8 },
		"trigger pulled": func(f *Frame) { f.Left.Trigger = 0.5 },
		"button pressed": func(f *Frame) { f.Right.AX = true },
		"stick pushed":   func(f *Frame) { f.Left.Stick[1] = -0.6 },
		"hand moved":     func(f *Frame) { f.Right.Pos[2] -= 0.05 },
	} {
		test := newKeepAwakeTest(t)
		test.keep.observe(restingFrame())
		test.broadcasts()
		test.clock = test.clock.Add(6 * time.Minute)
		test.keep.observe(restingFrame())
		if sent := test.broadcasts(); !equal(sent, []string{"automation_disable"}) {
			t.Fatalf("%s: setup sent %v", name, sent)
		}

		used := restingFrame()
		change(&used)
		test.keep.observe(used)
		if sent := test.broadcasts(); !equal(sent, []string{"prox_close"}) {
			t.Errorf("%s: sent %v, want prox_close", name, sent)
		}
	}
}

func TestKeepAwakeIgnoresUntrackedControllers(t *testing.T) {
	test := newKeepAwakeTest(t)
	test.keep.observe(restingFrame())
	test.broadcasts()
	test.clock = test.clock.Add(6 * time.Minute)
	untracked := restingFrame()
	untracked.Left.Tracked, untracked.Right.Tracked = false, false
	untracked.Right.Grip = 1 // stale values from before tracking was lost
	test.keep.observe(untracked)
	if sent := test.broadcasts(); !equal(sent, []string{"automation_disable"}) {
		t.Fatalf("sent %v, want automation_disable", sent)
	}
}

func TestKeepAwakeHoldsAgainAfterTheHeadsetWakes(t *testing.T) {
	test := newKeepAwakeTest(t)
	test.keep.observe(restingFrame())
	test.broadcasts()

	// The headset restarted: the stream stops and comes back, and the headset has
	// forgotten the setting even though the idle time has not passed.
	test.keep.observe(Frame{})
	test.clock = test.clock.Add(time.Minute)
	test.keep.observe(restingFrame())
	if sent := test.broadcasts(); !equal(sent, []string{"prox_close"}) {
		t.Fatalf("sent %v after the stream resumed, want prox_close", sent)
	}
}

func TestKeepAwakeWakeAndSleepCommands(t *testing.T) {
	test := newKeepAwakeTest(t)
	if err := test.keep.wake(context.Background()); err != nil {
		t.Fatal(err)
	}
	ran := strings.Join(test.adb.ran(), "\n")
	if !strings.Contains(ran, "input keyevent KEYCODE_WAKEUP") || !strings.Contains(ran, "prox_close") {
		t.Fatalf("wake ran:\n%s", ran)
	}
	if err := test.keep.sleep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ran := strings.Join(test.adb.ran(), "\n"); !strings.Contains(ran, "automation_disable") {
		t.Fatalf("sleep ran:\n%s", ran)
	}
	if sent := test.broadcasts(); len(sent) != 0 {
		t.Fatalf("sent %v after being told to sleep", sent)
	}
}

func TestKeepAwakeReleasesTheHeadsetOnClose(t *testing.T) {
	test := newKeepAwakeTest(t)
	test.keep.observe(restingFrame())
	test.broadcasts()
	test.keep.close()
	if ran := strings.Join(test.adb.ran(), "\n"); !strings.Contains(ran, "automation_disable") {
		t.Fatalf("close ran:\n%s", ran)
	}
}

func TestKeepAwakeReportsAMissingHeadset(t *testing.T) {
	test := newKeepAwakeTest(t)
	test.adb.devices = ""
	if err := test.keep.wake(context.Background()); err == nil {
		t.Fatal("expected an error with no headset connected")
	}
	if test.keep.status() != headsetKeepAwakeNoHeadset {
		t.Fatalf("status %q", test.keep.status())
	}
}

func TestKeepAwakeAttributes(t *testing.T) {
	conf, err := resource.TransformAttributeMap[*ControllerInputConfig](utils.AttributeMap{
		"hand": "right", "keep_headset_awake_while_in_use": true, "headset_sleep_after_idle_minutes": 2.5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !conf.KeepHeadsetAwakeWhileInUse || conf.HeadsetSleepAfterIdleMinutes != 2.5 {
		t.Errorf("attributes not decoded: %+v", conf.StreamConfig)
	}
	if (StreamConfig{}).KeepHeadsetAwakeWhileInUse {
		t.Error("keeping the headset awake should be off by default")
	}
	if err := (StreamConfig{HeadsetSleepAfterIdleMinutes: -1}).validate("x"); err == nil {
		t.Error("a negative idle time should be rejected")
	}
}
