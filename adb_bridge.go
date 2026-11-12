package questviammodule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.viam.com/rdk/logging"
)

// The Quest app reaches this module through `adb reverse`, which has to be set
// up again every time the cable is replugged or adb restarts. The bridge does
// that, and starts the app on the headset, so nobody has to run adb by hand.
// Installing adb and accepting the headset's USB debugging prompt stay manual.

const (
	// QuestAppPackage is the Android package of the Quest Godot app.
	QuestAppPackage = "com.viam.questteleop"

	adbBridgeInterval   = 3 * time.Second
	adbCommandTimeout   = 5 * time.Second
	appLaunchMinSpacing = 30 * time.Second
)

// Bridge states reported in status as "adb_bridge".
const (
	adbBridgeStarting     = "starting"
	adbBridgeReceiving    = "receiving data"
	adbBridgeNoAdb        = "adb not found: install adb or set adb_path"
	adbBridgeNoHeadset    = "no headset connected over USB"
	adbBridgeUnauthorized = "headset is waiting for approval: put it on and accept the USB debugging prompt"
	adbBridgeBridged      = "port bridged, waiting for the Quest app to send data"
)

// adbRunner runs adb with the given arguments and returns its output.
type adbRunner func(ctx context.Context, args ...string) (string, error)

var errAdbNotFound = errors.New("adb not found")

// newAdbRunner finds adb and returns a runner for it. viam-server often runs with
// a minimal PATH, so common install locations are checked as well.
func newAdbRunner(configuredPath string) adbRunner {
	var resolved string
	var mu sync.Mutex
	find := func() string {
		mu.Lock()
		defer mu.Unlock()
		if resolved != "" {
			return resolved
		}
		candidates := []string{}
		if configuredPath != "" {
			candidates = append(candidates, configuredPath)
		} else {
			if path, err := exec.LookPath("adb"); err == nil {
				candidates = append(candidates, path)
			}
			candidates = append(candidates, "/usr/bin/adb", "/usr/local/bin/adb", "/opt/homebrew/bin/adb",
				"/usr/lib/android-sdk/platform-tools/adb")
			if home, err := os.UserHomeDir(); err == nil {
				candidates = append(candidates,
					filepath.Join(home, "Library/Android/sdk/platform-tools/adb"),
					filepath.Join(home, "Android/Sdk/platform-tools/adb"))
			}
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				resolved = candidate
				return resolved
			}
		}
		return ""
	}
	return func(ctx context.Context, args ...string) (string, error) {
		path := find()
		if path == "" {
			return "", errAdbNotFound
		}
		out, err := exec.CommandContext(ctx, path, args...).CombinedOutput()
		return string(out), err
	}
}

// adbBridge keeps the headset's port bridged to this module while no data is
// arriving, and starts the Quest app if it is not running.
type adbBridge struct {
	logger    logging.Logger
	run       adbRunner
	hostPort  string
	receiving func() bool
	now       func() time.Time

	cancel context.CancelFunc
	done   chan struct{}

	mu         sync.Mutex
	state      string
	lastLaunch time.Time
}

func newAdbBridge(run adbRunner, hostPort string, receiving func() bool, logger logging.Logger) *adbBridge {
	return &adbBridge{
		logger:    logger,
		run:       run,
		hostPort:  hostPort,
		receiving: receiving,
		now:       time.Now,
		state:     adbBridgeStarting,
	}
}

func (b *adbBridge) start() {
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		ticker := time.NewTicker(adbBridgeInterval)
		defer ticker.Stop()
		for {
			b.tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (b *adbBridge) close() {
	if b.cancel != nil {
		b.cancel()
		<-b.done
	}
}

func (b *adbBridge) status() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *adbBridge) setState(state string) {
	b.mu.Lock()
	changed := b.state != state
	b.state = state
	b.mu.Unlock()
	if !changed {
		return
	}
	switch state {
	case adbBridgeNoAdb, adbBridgeUnauthorized:
		b.logger.Warnf("adb bridge: %s", state)
	default:
		b.logger.Infof("adb bridge: %s", state)
	}
}

// tick does one round: nothing while data is arriving, otherwise bridge the port
// on the first authorized headset and make sure the app is running.
func (b *adbBridge) tick(ctx context.Context) {
	if b.receiving() {
		b.setState(adbBridgeReceiving)
		return
	}

	out, err := b.adb(ctx, "devices")
	if errors.Is(err, errAdbNotFound) {
		b.setState(adbBridgeNoAdb)
		return
	}
	if err != nil {
		b.logger.Debugf("adb devices failed: %v: %s", err, strings.TrimSpace(out))
		b.setState(adbBridgeNoHeadset)
		return
	}
	serial, unauthorized := parseAdbDevices(out)
	if serial == "" {
		if unauthorized {
			b.setState(adbBridgeUnauthorized)
		} else {
			b.setState(adbBridgeNoHeadset)
		}
		return
	}

	// The app always connects to DefaultPort on the headset; the module may be
	// configured to listen on a different port on this machine.
	if out, err := b.adb(ctx, "-s", serial, "reverse", fmt.Sprintf("tcp:%d", DefaultPort), "tcp:"+b.hostPort); err != nil {
		b.logger.Debugf("adb reverse failed: %v: %s", err, strings.TrimSpace(out))
		b.setState(adbBridgeNoHeadset)
		return
	}
	b.setState(adbBridgeBridged)
	b.launchAppIfNotRunning(ctx, serial)
}

// launchAppIfNotRunning starts the Quest app when it has no process. An app that
// is running but paused (the headset is off someone's head) is left alone.
func (b *adbBridge) launchAppIfNotRunning(ctx context.Context, serial string) {
	if out, err := b.adb(ctx, "-s", serial, "shell", "pidof", QuestAppPackage); err == nil && strings.TrimSpace(out) != "" {
		return
	}
	b.mu.Lock()
	tooSoon := !b.lastLaunch.IsZero() && b.now().Sub(b.lastLaunch) < appLaunchMinSpacing
	if !tooSoon {
		b.lastLaunch = b.now()
	}
	b.mu.Unlock()
	if tooSoon {
		return
	}
	out, err := b.adb(ctx, "-s", serial, "shell", "monkey", "-p", QuestAppPackage, "-c", "android.intent.category.LAUNCHER", "1")
	if err != nil || strings.Contains(out, "No activities found") {
		b.logger.Warnf("could not start the Quest app (%s) on the headset; is it installed? %v %s",
			QuestAppPackage, err, strings.TrimSpace(out))
		return
	}
	b.logger.Infof("started the Quest app on the headset")
}

func (b *adbBridge) adb(ctx context.Context, args ...string) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, adbCommandTimeout)
	defer cancel()
	return b.run(callCtx, args...)
}

// parseAdbDevices reads `adb devices` output. It returns the serial of the first
// authorized device, and whether any device is waiting for approval.
func parseAdbDevices(out string) (serial string, unauthorized bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[1] {
		case "device":
			if serial == "" {
				serial = fields[0]
			}
		case "unauthorized":
			unauthorized = true
		}
	}
	return serial, unauthorized
}
