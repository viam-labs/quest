# quest Module

The `viam:quest` module exposes Meta Quest controllers as standard Viam components. It is fed by the [Quest Godot app](https://github.com/viam-labs/quest-godot-app), which streams controller poses and button state over USB.

1. **`viam:quest:controller-pose-tracker`** — A pose tracker that reports both controllers as the bodies `left` and `right`.
2. **`viam:quest:controller-input`** — An input controller for one controller's trigger, grip, thumbstick and buttons, with an optional link that starts and stops a teleop service and drives a gripper, and optional button actions such as sending an arm home.

The module does not move arms. Anything that reads a pose tracker or an input controller can use it, for example [`viam:teleop:clutch`](https://github.com/viam-modules/teleop).

### How the data arrives

The Quest app connects to `127.0.0.1:9001` on the headset and writes one JSON line per rendered frame (about 72 a second). `adb reverse` bridges that port over USB to the machine running `viam-server`, where this module listens. Components with the same `host` and `port` share one connection, and the first one to start decides the connection settings.

By default the module sets up that bridge itself (`adb_bridge`): while no data is arriving it looks for a headset every three seconds, runs `adb reverse`, and starts the Quest app if it is not running. Two things stay manual, once per machine:

- Install `adb` on the machine running `viam-server` (for example `apt install adb`).
- The first time the headset is plugged in, put it on and accept the USB debugging prompt with "always allow".

Port 9000 cannot be used: the Quest refuses to bind it. If no frame arrives for `stale_after_ms`, both controllers count as untracked and every button as released.

---

## Model: `viam:quest:controller-pose-tracker`

**API:** `rdk:component:pose_tracker`

Reports the bodies `left` and `right`. A controller that is not tracked is left out of the result.

Poses are in millimeters and Viam's axes, in the component's own frame:

|       | Quest (OpenXR)   | Reported    |
| ----- | ---------------- | ----------- |
| Units | meters           | millimeters |
| X     | right            | forward     |
| Y     | up               | left        |
| Z     | towards the user | up          |

Give the component a `frame` so consumers can rotate its poses into `world`. "Forward" is wherever the headset's play space faces, so the frame's orientation is where that gets lined up with the robot.

### Configuration

```json
{
  "port": 9001,
  "host": "127.0.0.1",
  "stale_after_ms": 200,
  "adb_bridge": true,
  "adb_path": "<string>",
  "keep_headset_awake_while_in_use": false,
  "headset_sleep_after_idle_minutes": 5
}
```

| Name                               | Type   | Required | Description                                                                                                                                           |
| ---------------------------------- | ------ | -------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| `port`                             | int    | No       | TCP port to listen on for the Quest app. Defaults to `9001`.                                                                                          |
| `host`                             | string | No       | Address to listen on. Defaults to `127.0.0.1`, which is all `adb reverse` needs.                                                                      |
| `stale_after_ms`                   | int    | No       | How long without a frame before the controllers count as untracked and released. Defaults to `200`.                                                   |
| `adb_bridge`                       | bool   | No       | Keep `adb reverse` set up and start the Quest app on the headset. Set to `false` to run `adb reverse tcp:9001 tcp:9001` yourself. Defaults to `true`. |
| `adb_path`                         | string | No       | Path to `adb`, when it is not on the PATH or in a usual location.                                                                                     |
| `keep_headset_awake_while_in_use`  | bool   | No       | Hold the headset awake while the controllers are in use, so it can sit on a desk or mount. See [Headset off](#headset-off). Defaults to `false`.       |
| `headset_sleep_after_idle_minutes` | float  | No       | How long the controllers can be idle before the headset is allowed to sleep again. Defaults to `5`.                                                   |

Example component with a frame:

```json
{
  "name": "quest-poses",
  "api": "rdk:component:pose_tracker",
  "model": "viam:quest:controller-pose-tracker",
  "attributes": {},
  "frame": { "parent": "world" }
}
```

### DoCommand

**`status`** — Report the connection to the Quest app.

```json
{ "command": "status" }
```

Returns:

```json
{
  "listening_on": "127.0.0.1:9001",
  "connected": true,
  "receiving": true,
  "frames_received": 5120,
  "last_frame_age_ms": 6,
  "left_tracked": true,
  "right_tracked": true,
  "adb_bridge": "receiving data",
  "headset_keep_awake": "holding the headset awake"
}
```

`adb_bridge` is one of `receiving data`, `port bridged, waiting for the Quest app to send data`, `no headset connected over USB`, `headset is waiting for approval: put it on and accept the USB debugging prompt`, `adb not found: install adb or set adb_path`, or `off`.

`headset_keep_awake` is one of `holding the headset awake`, `headset may sleep: controllers idle`, `no headset reachable over adb`, or `off`.

**`wake_headset`** — Wake a sleeping headset and hold it awake. Needs `keep_headset_awake_while_in_use`. Returns the status.

```json
{ "command": "wake_headset" }
```

**`sleep_headset`** — Let the headset sleep now instead of waiting for the idle time. Needs `keep_headset_awake_while_in_use`. Returns the status.

```json
{ "command": "sleep_headset" }
```

### Headset off

A Quest sleeps a few seconds after it is taken off, and the stream stops with it. With `keep_headset_awake_while_in_use` set on every Quest component, the module tells the headset to behave as if it is worn while frames are arriving and a controller is pressed or moved, and hands control back to the headset's wear sensor after `headset_sleep_after_idle_minutes` of no use. An awake headset can draw more than a USB-A port supplies, so it only gains charge while asleep unless it has a separate power supply. The headset tracks the controllers with its own cameras, so keep it still and facing where your hands will be.

---

## Model: `viam:quest:controller-input`

**API:** `rdk:component:input_controller`

One component per controller.

| Control       | Quest input                                           | Values  |
| ------------- | ----------------------------------------------------- | ------- |
| `AbsoluteX`   | Thumbstick left/right                                 | -1 to 1 |
| `AbsoluteY`   | Thumbstick down/up                                    | -1 to 1 |
| `AbsoluteZ`   | Index trigger                                         | 0 to 1  |
| `AbsoluteRZ`  | Side grip                                             | 0 to 1  |
| `ButtonLT`    | Grip squeezed (pressed above 0.6, released below 0.4) | 0 or 1  |
| `ButtonRT`    | Trigger pulled (same thresholds)                      | 0 or 1  |
| `ButtonSouth` | A (right) or X (left)                                 | 0 or 1  |
| `ButtonNorth` | B (right) or Y (left)                                 | 0 or 1  |
| `ButtonMenu`  | Menu button                                           | 0 or 1  |

The optional teleop link covers what `viam:teleop:clutch` needs from outside: something to start and stop it, and something to drive a gripper for pose-tracker hands. The grip starts and stops the teleop service and the trigger drives the gripper. All motion logic stays in the teleop service.

### Configuration

```json
{
  "hand": "right",
  "teleop_service": "<string>",
  "teleop_pair": "right",
  "gripper": "<string>",
  "gripper_mode": "command",
  "gripper_command": { "set": "$steps" },
  "gripper_range": 850,
  "gripper_invert": false,
  "gripper_requires_grip": true,
  "button_actions": {
    "south": { "switch": "arm-right-reset", "position": 2 }
  },
  "port": 9001,
  "host": "127.0.0.1",
  "stale_after_ms": 200,
  "adb_bridge": true,
  "adb_path": "<string>",
  "keep_headset_awake_while_in_use": false,
  "headset_sleep_after_idle_minutes": 5
}
```

| Name                               | Type   | Required | Description                                                                                                                                                                                                   |
| ---------------------------------- | ------ | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `hand`                             | string | Yes      | `left` or `right`.                                                                                                                                                                                            |
| `teleop_service`                   | string | No       | Service sent `{"command": "start", "pair": ...}` when the grip is squeezed and `{"command": "stop", "pair": ...}` when it is released, such as `viam:teleop:clutch`.                                          |
| `teleop_pair`                      | string | No       | Pair name sent with start and stop. Defaults to the hand. Needs `teleop_service`.                                                                                                                             |
| `gripper`                          | string | No       | Gripper driven by the trigger.                                                                                                                                                                                |
| `gripper_mode`                     | string | No       | `open_close` calls `Grab` when the trigger passes 0.6 and `Open` below 0.4. `command` sends `gripper_command` so the gripper follows the trigger. Defaults to `open_close`. Needs `gripper`.                  |
| `gripper_command`                  | object | No       | DoCommand template for `command` mode. `"$steps"` becomes `round(opening / 100 × gripper_range)` and `"$pct"` the opening percentage, where 100 is fully open (trigger released). Required in `command` mode. |
| `gripper_range`                    | float  | No       | Value of `$steps` when fully open. Defaults to `850`. Needs `gripper`.                                                                                                                                        |
| `gripper_invert`                   | bool   | No       | Flip the opening, for grippers whose largest value is closed. Defaults to `false`. Needs `gripper`.                                                                                                           |
| `gripper_requires_grip`            | bool   | No       | Only drive the gripper while the grip is held. Set to `false` to use the trigger at any time; the arm still needs the grip. Defaults to `true`. Needs `gripper`.                                              |
| `button_actions`                   | object | No       | Switch positions to set when a button is pressed. Keys are `south` (A or X), `north` (B or Y) and `menu`; each value is `{"switch": "<name>", "position": <int>}`. See [Button actions](#button-actions).          |
| `port`                             | int    | No       | TCP port to listen on for the Quest app. Defaults to `9001`.                                                                                                                                                  |
| `host`                             | string | No       | Address to listen on. Defaults to `127.0.0.1`, which is all `adb reverse` needs.                                                                                                                              |
| `stale_after_ms`                   | int    | No       | How long without a frame before the controllers count as untracked and released. Defaults to `200`.                                                                                                           |
| `adb_bridge`                       | bool   | No       | Keep `adb reverse` set up and start the Quest app on the headset. Set to `false` to run `adb reverse tcp:9001 tcp:9001` yourself. Defaults to `true`.                                                         |
| `adb_path`                         | string | No       | Path to `adb`, when it is not on the PATH or in a usual location.                                                                                                                                             |
| `keep_headset_awake_while_in_use`  | bool   | No       | Hold the headset awake while the controllers are in use, so it can sit on a desk or mount. See [Headset off](#headset-off). Defaults to `false`.                                                               |
| `headset_sleep_after_idle_minutes` | float  | No       | How long the controllers can be idle before the headset is allowed to sleep again. Defaults to `5`.                                                                                                           |

How the teleop link behaves:

- The grip is a deadman's switch. By default the gripper is only commanded while the grip is held, at most 30 times a second.
- With `gripper_requires_grip` set to `false`, the gripper follows the trigger whenever the controller is tracked. If tracking or the stream is lost, it holds its last position instead of opening.
- If the stream goes stale, the grip counts as released and `stop` is sent.
- A refused `start` (usually because the hand is not tracked yet) is retried five times, then dropped until the grip is squeezed again.
- If the teleop service ends the session by itself, for example on lost tracking, release and squeeze the grip again to restart.

### Button actions

`button_actions` sets a switch to a position when a button is pressed. With an [`erh:vmodutils:arm-position-saver`](https://github.com/erh/vmodutils#model-erhvmodutilsarm-position-saver) switch, position `2` moves the arm to its saved pose, so a button can send the arm home:

```json
"button_actions": {
  "south": { "switch": "arm-right-reset", "position": 2 }
}
```

- An action runs once per press, not repeatedly while the button is held.
- Presses are ignored while the grip is held, so the arm is never sent home mid-move, and while a previous action is still running.
- While an action runs, the teleop link holds teleop off: squeezing the grip during the move starts teleop only once the move finishes.
- An action that takes longer than a minute is cancelled.

### DoCommand

`status`, `wake_headset` and `sleep_headset` work as on [`controller-pose-tracker`](#model-viamquestcontroller-pose-tracker). With the teleop link configured, `status` also reports:

```json
{
  "teleop_pair": "right",
  "teleop_engaged": true,
  "gripper_commands_sent": 42,
  "gripper_opening_pct": 100,
  "link_last_error": "<string>"
}
```

With `button_actions` configured, `status` also reports:

```json
{
  "button_actions_run": 3,
  "button_action_running": "",
  "button_action_last_error": "<string>"
}
```

---

## Example: two arms through `viam:teleop:clutch`

[`examples/two-arm-rig-quest-with-teleop-clutch.json`](examples/two-arm-rig-quest-with-teleop-clutch.json) adds to a machine that already has two arms and grippers: the pose tracker, an input controller per hand linked to a clutch service, and the clutch service with a pair per arm. It is written for a uFactory gripper on the right (range 850) and a Robotiq on the left (range 255, inverted). Before using it, make sure no other teleop service can drive the same arms, and set the yaw in the pose tracker's `frame` so pushing a controller forward moves the arm forward.

## Development

```sh
make test
make module
```

With a Quest plugged in, `QUEST_LIVE_ADB=1 go test -run 'TestLive' -v .` checks the adb bridge and the headset wake and sleep against the real headset.

`cmd/print-quest-state` connects to a running `viam-server` and prints the poses and active controls a few times a second. Add `-arm <name>` to also print an arm's end position.

```sh
go run ./cmd/print-quest-state -address localhost:8085
```
