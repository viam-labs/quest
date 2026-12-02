package quest

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/logging"
)

// Button names accepted in button_actions.
const (
	ButtonSouth = "south" // A on the right controller, X on the left
	ButtonNorth = "north" // B on the right controller, Y on the left
	ButtonMenu  = "menu"
)

var buttonActionControls = map[string]input.Control{
	ButtonSouth: LowerFaceControl,
	ButtonNorth: UpperFaceControl,
	ButtonMenu:  MenuControl,
}

const buttonActionTimeout = time.Minute

// ButtonAction sets a switch to a position when a button is pressed, such as an
// erh:vmodutils:arm-position-saver switch that sends an arm home with position 2.
type ButtonAction struct {
	Switch   string `json:"switch"`
	Position uint32 `json:"position"`
}

func validateButtonActions(path string, actions map[string]ButtonAction) ([]string, error) {
	var deps []string
	for button, action := range actions {
		if _, ok := buttonActionControls[button]; !ok {
			return nil, fmt.Errorf("%s.button_actions: unknown button %q, use %q, %q or %q", path, button, ButtonSouth, ButtonNorth, ButtonMenu)
		}
		if action.Switch == "" {
			return nil, fmt.Errorf("%s.button_actions.%s: switch is required", path, button)
		}
		deps = append(deps, action.Switch)
	}
	sort.Strings(deps)
	return deps, nil
}

// positionSetter is the part of a switch a button action uses.
type positionSetter interface {
	SetPosition(ctx context.Context, position uint32, extra map[string]interface{}) error
}

type boundButtonAction struct {
	button     string
	switchName string
	position   uint32
	target     positionSetter
}

// buttonActions runs one action at a time, in its own goroutine so a long move never
// holds up the Quest's stream. Teleop for this controller is held off while it runs,
// so the clutch and the move do not fight over the arm.
type buttonActions struct {
	logger  logging.Logger
	actions map[input.Control]boundButtonAction
	link    *teleopLink // nil when no teleop service is configured

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	running   string
	runs      uint64
	lastError string
}

func newButtonActions(actions []boundButtonAction, link *teleopLink, logger logging.Logger) *buttonActions {
	ctx, cancel := context.WithCancel(context.Background())
	b := &buttonActions{
		logger:  logger,
		actions: map[input.Control]boundButtonAction{},
		link:    link,
		ctx:     ctx,
		cancel:  cancel,
	}
	for _, action := range actions {
		b.actions[buttonActionControls[action.button]] = action
	}
	return b
}

func (b *buttonActions) handles(control input.Control) bool {
	_, ok := b.actions[control]
	return ok
}

// pressed runs the action bound to control. Presses are ignored while the grip is
// held (the arm is being driven) or while another action is still running.
func (b *buttonActions) pressed(control input.Control, gripHeld bool) {
	action, ok := b.actions[control]
	if !ok {
		return
	}
	if gripHeld {
		b.logger.Infof("button %s ignored: release the grip first", action.button)
		return
	}
	b.mu.Lock()
	if b.running != "" {
		b.mu.Unlock()
		b.logger.Infof("button %s ignored: %s is still running", action.button, b.running)
		return
	}
	b.running = action.button
	b.mu.Unlock()

	if b.link != nil {
		b.link.setPaused(true)
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.logger.Infof("button %s: setting %s to position %d", action.button, action.switchName, action.position)
		ctx, cancel := context.WithTimeout(b.ctx, buttonActionTimeout)
		err := action.target.SetPosition(ctx, action.position, nil)
		cancel()

		b.mu.Lock()
		b.running = ""
		b.runs++
		if err != nil {
			b.lastError = fmt.Sprintf("button %s: %s: %v", action.button, action.switchName, err)
		} else {
			b.lastError = ""
		}
		b.mu.Unlock()
		if err != nil {
			b.logger.Warnf("button %s: setting %s to position %d: %v", action.button, action.switchName, action.position, err)
		} else {
			b.logger.Infof("button %s: %s reached position %d", action.button, action.switchName, action.position)
		}
		if b.link != nil {
			b.link.setPaused(false)
		}
	}()
}

func (b *buttonActions) status() map[string]interface{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	status := map[string]interface{}{
		"button_actions_run":    float64(b.runs),
		"button_action_running": b.running,
	}
	if b.lastError != "" {
		status["button_action_last_error"] = b.lastError
	}
	return status
}

// close cancels a running action and waits for it to finish.
func (b *buttonActions) close() {
	b.cancel()
	b.wg.Wait()
}
