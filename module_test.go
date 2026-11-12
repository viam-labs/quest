package questviammodule

import (
	"context"
	"fmt"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/components/posetracker"
	"go.viam.com/rdk/logging"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestOpenXRToViamPosePosition(t *testing.T) {
	// 0.1 m right, 0.2 m up, 0.3 m in front of the user (OpenXR forward is -Z).
	pose := openXRToViamPose([3]float64{0.1, 0.2, -0.3}, [4]float64{0, 0, 0, 1})
	p := pose.Point()
	if !near(p.X, 300) || !near(p.Y, -100) || !near(p.Z, 200) {
		t.Fatalf("got %v, want forward 300, left -100, up 200 mm", p)
	}
	q := pose.Orientation().Quaternion()
	if !near(q.Real, 1) || !near(q.Imag, 0) || !near(q.Jmag, 0) || !near(q.Kmag, 0) {
		t.Fatalf("identity rotation should stay identity, got %v", q)
	}
}

func TestOpenXRToViamPoseRotation(t *testing.T) {
	// A 90 degree turn to the left about OpenXR's up axis (Y) must become a
	// 90 degree turn about Viam's up axis (Z).
	s := math.Sqrt(0.5)
	pose := openXRToViamPose([3]float64{}, [4]float64{0, s, 0, s})
	q := pose.Orientation().Quaternion()
	if !near(q.Real, s) || !near(q.Imag, 0) || !near(q.Jmag, 0) || !near(q.Kmag, s) {
		t.Fatalf("got %v, want a 90 degree rotation about Z", q)
	}
}

// testStream starts a stream on a free port and returns a function that sends
// one line to it as the Quest app would.
func testStream(t *testing.T, staleAfter time.Duration) (*ControllerStream, func(line string)) {
	t.Helper()
	stream, err := NewControllerStream("127.0.0.1:0", staleAfter, logging.NewTestLogger(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.Close)
	conn, err := net.Dial("tcp", stream.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return stream, func(line string) {
		t.Helper()
		if _, err := fmt.Fprintln(conn, line); err != nil {
			t.Fatal(err)
		}
	}
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const rightTrackedLine = `{"t_ms":1,"left":{"tracked":false,"pos":[0,0,0],"quat":[0,0,0,1],"trigger":0,"grip":0,"stick":[0,0],"ax":false,"by":false,"menu":false},` +
	`"right":{"tracked":true,"pos":[0.1,0.2,-0.3],"quat":[0,0,0,1],"trigger":0.5,"grip":1.0,"stick":[0.25,-0.5],"ax":true,"by":false,"menu":false}}`

func TestPoseTrackerReportsOnlyTrackedBodies(t *testing.T) {
	stream, send := testStream(t, time.Second)
	tracker := newControllerPoseTrackerFromStream(posetracker.Named("quest-poses"), stream, nil, logging.NewTestLogger(t))
	ctx := context.Background()

	poses, err := tracker.Poses(ctx, nil, nil)
	if err != nil || len(poses) != 0 {
		t.Fatalf("before any data: got %v, %v; want no poses", poses, err)
	}

	send("this is not json")
	send(rightTrackedLine)
	waitFor(t, "the frame", func() bool { _, fresh := stream.Latest(); return fresh })

	poses, err = tracker.Poses(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := poses[LeftBody]; ok {
		t.Fatal("the untracked left controller must be left out")
	}
	right, ok := poses[RightBody]
	if !ok {
		t.Fatal("the tracked right controller is missing")
	}
	if right.Parent() != "quest-poses" {
		t.Fatalf("pose frame is %q, want the tracker's own name", right.Parent())
	}
	if p := right.Pose().Point(); !near(p.X, 300) || !near(p.Y, -100) || !near(p.Z, 200) {
		t.Fatalf("right pose is %v", p)
	}

	if _, err := tracker.Poses(ctx, []string{"head"}, nil); err == nil {
		t.Fatal("an unknown body should be an error")
	}
}

func TestPoseTrackerDropsBodiesWhenStale(t *testing.T) {
	stream, send := testStream(t, 40*time.Millisecond)
	tracker := newControllerPoseTrackerFromStream(posetracker.Named("quest-poses"), stream, nil, logging.NewTestLogger(t))
	send(rightTrackedLine)
	waitFor(t, "the frame", func() bool {
		poses, _ := tracker.Poses(context.Background(), nil, nil)
		return len(poses) == 1
	})
	waitFor(t, "the pose to go stale", func() bool {
		poses, _ := tracker.Poses(context.Background(), nil, nil)
		return len(poses) == 0
	})
}

func TestInputControllerEventsAndStaleRelease(t *testing.T) {
	stream, send := testStream(t, 40*time.Millisecond)
	controller := newControllerInputFromStream(input.Named("quest-right"), RightBody, stream, nil, nil, logging.NewTestLogger(t))
	ctx := context.Background()

	var mu sync.Mutex
	var gripEvents []input.EventType
	err := controller.RegisterControlCallback(ctx, GripPressedControl, []input.EventType{input.ButtonChange},
		func(_ context.Context, ev input.Event) {
			mu.Lock()
			defer mu.Unlock()
			gripEvents = append(gripEvents, ev.Event)
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	gripEventCount := func() int { mu.Lock(); defer mu.Unlock(); return len(gripEvents) }

	send(rightTrackedLine)
	waitFor(t, "the grip press", func() bool { return gripEventCount() == 1 })

	events, err := controller.Events(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[input.Control]float64{
		ThumbstickXControl: 0.25, ThumbstickYControl: -0.5, TriggerControl: 0.5, GripControl: 1,
		GripPressedControl: 1, TriggerPressedControl: 0, LowerFaceControl: 1, UpperFaceControl: 0, MenuControl: 0,
	}
	for control, value := range want {
		if !near(events[control].Value, value) {
			t.Errorf("%s = %v, want %v", control, events[control].Value, value)
		}
	}

	// No more data: the watchdog must release the grip and zero everything.
	waitFor(t, "the grip release after the stream went stale", func() bool { return gripEventCount() == 2 })
	mu.Lock()
	got := append([]input.EventType(nil), gripEvents...)
	mu.Unlock()
	if got[0] != input.ButtonPress || got[1] != input.ButtonRelease {
		t.Fatalf("grip events were %v, want press then release", got)
	}
	events, _ = controller.Events(ctx, nil)
	for control, event := range events {
		if event.Value != 0 {
			t.Errorf("%s = %v after going stale, want 0", control, event.Value)
		}
	}
}

func TestInputControllerGripHysteresis(t *testing.T) {
	stream, _ := testStream(t, time.Second)
	controller := newControllerInputFromStream(input.Named("quest-left"), LeftBody, stream, nil, nil, logging.NewTestLogger(t))
	pressed := func() bool {
		events, _ := controller.Events(context.Background(), nil)
		return events[GripPressedControl].Value == 1
	}
	for _, step := range []struct {
		grip float64
		want bool
	}{{0.5, false}, {0.7, true}, {0.5, true}, {0.3, false}, {0.5, false}} {
		controller.handleFrame(Frame{Left: HandState{Tracked: true, Grip: step.grip}})
		if pressed() != step.want {
			t.Fatalf("grip %.1f: pressed = %v, want %v", step.grip, pressed(), step.want)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	if _, _, err := (&ControllerInputConfig{Hand: "middle"}).Validate("x"); err == nil {
		t.Error("an unknown hand should fail validation")
	}
	if _, _, err := (&ControllerInputConfig{Hand: "left"}).Validate("x"); err != nil {
		t.Errorf("a valid config failed: %v", err)
	}
	if _, _, err := (&ControllerPoseTrackerConfig{StreamConfig: StreamConfig{Port: 70000}}).Validate("x"); err == nil {
		t.Error("an out-of-range port should fail validation")
	}
	if addr := (StreamConfig{}).addr(); addr != "127.0.0.1:9001" {
		t.Errorf("default address is %s", addr)
	}
}
