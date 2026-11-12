package questviammodule

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/utils"
)

// fakeAdb answers adb commands from a script and records what was run.
type fakeAdb struct {
	mu         sync.Mutex
	commands   []string
	missing    bool   // adb is not installed
	devices    string // output of `adb devices`
	appRunning bool
}

func (f *fakeAdb) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing {
		return "", errAdbNotFound
	}
	command := strings.Join(args, " ")
	f.commands = append(f.commands, command)
	switch {
	case command == "devices":
		return "List of devices attached\n" + f.devices, nil
	case strings.Contains(command, "pidof"):
		if f.appRunning {
			return "12345\n", nil
		}
		return "", errors.New("exit status 1")
	case strings.Contains(command, "monkey"):
		f.appRunning = true
		return "Events injected: 1\n", nil
	}
	return "", nil
}

func (f *fakeAdb) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.commands...)
	f.commands = nil
	return out
}

func testBridge(t *testing.T, adb *fakeAdb, receiving *bool) *adbBridge {
	t.Helper()
	return newAdbBridge(adb.run, "9001", func() bool { return *receiving }, logging.NewTestLogger(t))
}

func TestBridgeDoesNothingWhileReceiving(t *testing.T) {
	adb, receiving := &fakeAdb{devices: "QUEST1\tdevice\n"}, true
	bridge := testBridge(t, adb, &receiving)
	bridge.tick(context.Background())
	if ran := adb.ran(); len(ran) != 0 {
		t.Fatalf("ran %v while data was arriving", ran)
	}
	if bridge.status() != adbBridgeReceiving {
		t.Fatalf("status %q", bridge.status())
	}
}

func TestBridgeReportsWhyItCannotBridge(t *testing.T) {
	receiving := false
	for name, tc := range map[string]struct {
		adb  *fakeAdb
		want string
	}{
		"adb missing":          {&fakeAdb{missing: true}, adbBridgeNoAdb},
		"nothing plugged in":   {&fakeAdb{}, adbBridgeNoHeadset},
		"waiting for approval": {&fakeAdb{devices: "QUEST1\tunauthorized\n"}, adbBridgeUnauthorized},
	} {
		bridge := testBridge(t, tc.adb, &receiving)
		bridge.tick(context.Background())
		if bridge.status() != tc.want {
			t.Errorf("%s: status %q, want %q", name, bridge.status(), tc.want)
		}
		for _, command := range tc.adb.ran() {
			if strings.Contains(command, "reverse") || strings.Contains(command, "monkey") {
				t.Errorf("%s: should not have run %q", name, command)
			}
		}
	}
}

func TestBridgeBridgesPortAndStartsApp(t *testing.T) {
	adb, receiving := &fakeAdb{devices: "QUEST1\tdevice\n"}, false
	bridge := testBridge(t, adb, &receiving)
	bridge.hostPort = "9100" // the module listens elsewhere; the app still uses 9001

	bridge.tick(context.Background())
	want := []string{
		"devices",
		"-s QUEST1 reverse tcp:9001 tcp:9100",
		"-s QUEST1 shell pidof " + QuestAppPackage,
		"-s QUEST1 shell monkey -p " + QuestAppPackage + " -c android.intent.category.LAUNCHER 1",
	}
	if ran := adb.ran(); !equal(ran, want) {
		t.Fatalf("ran %v, want %v", ran, want)
	}
	if bridge.status() != adbBridgeBridged {
		t.Fatalf("status %q", bridge.status())
	}

	// The app is now running but paused (still no data): bridge again, do not relaunch.
	bridge.tick(context.Background())
	for _, command := range adb.ran() {
		if strings.Contains(command, "monkey") {
			t.Fatal("relaunched an app that is already running")
		}
	}
}

func TestBridgeDoesNotRelaunchAppTooOften(t *testing.T) {
	adb, receiving := &fakeAdb{devices: "QUEST1\tdevice\n"}, false
	bridge := testBridge(t, adb, &receiving)
	clock := time.Now()
	bridge.now = func() time.Time { return clock }
	launches := func() int {
		n := 0
		for _, command := range adb.ran() {
			if strings.Contains(command, "monkey") {
				n++
			}
		}
		return n
	}

	bridge.tick(context.Background())
	if launches() != 1 {
		t.Fatal("expected the first launch")
	}
	// The app died straight away (for example it is not installed properly).
	adb.mu.Lock()
	adb.appRunning = false
	adb.mu.Unlock()
	bridge.tick(context.Background())
	if launches() != 0 {
		t.Fatal("launched again within the spacing")
	}
	clock = clock.Add(appLaunchMinSpacing + time.Second)
	bridge.tick(context.Background())
	if launches() != 1 {
		t.Fatal("expected a launch after the spacing")
	}
}

func TestBridgeUsesFirstAuthorizedDevice(t *testing.T) {
	serial, unauthorized := parseAdbDevices("List of devices attached\nAAA\tunauthorized\nBBB\tdevice\nCCC\tdevice\n\n")
	if serial != "BBB" || !unauthorized {
		t.Fatalf("got %q, %v", serial, unauthorized)
	}
}

func TestAdbBridgeAttributes(t *testing.T) {
	if !(StreamConfig{}).adbBridgeEnabled() {
		t.Error("the bridge should be on by default")
	}
	conf, err := resource.TransformAttributeMap[*ControllerPoseTrackerConfig](utils.AttributeMap{"adb_bridge": false, "adb_path": "/opt/adb"})
	if err != nil {
		t.Fatal(err)
	}
	if conf.adbBridgeEnabled() || conf.AdbPath != "/opt/adb" {
		t.Errorf("attributes not decoded: %+v", conf.StreamConfig)
	}
}
