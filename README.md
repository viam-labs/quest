# quest

A Viam module that exposes Meta Quest controllers as standard Viam components.
It is fed by the [Quest Godot app](https://github.com/viam-labs/quest-godot-app),
which sends controller poses and button state over USB.

The module does not move arms. It reports where the controllers are and what is
pressed, so any service that reads a pose tracker or an input controller can use
it, for example [`viam:teleop:clutch`](https://github.com/viam-modules/teleop).
An [optional link](#optional-teleop-and-gripper-link) lets the grip start and
stop such a service and the trigger drive a gripper.

## Requires the Quest Godot app

This module does nothing without the app running on the headset. Build and
install it from [viam-labs/quest-godot-app](https://github.com/viam-labs/quest-godot-app);
its README covers the Android setup, installing the APK, and the format of the
stream this module reads.

## How the data arrives

The Quest app connects to `127.0.0.1:9001` on the headset and writes one JSON
line per rendered frame (about 72 a second). `adb reverse` bridges that port
over the USB-C cable to the machine running `viam-server`, where this module
listens.

The module sets that bridge up itself. While no data is arriving it looks for a
headset every three seconds, runs `adb reverse`, and starts the Quest app if it
is not running, so replugging the cable needs no manual step. Two things remain
manual, once per machine:

- **Install `adb`** on the machine running `viam-server` (for example
  `apt install adb`).
- **Approve the machine on the headset.** The first time it is plugged in, put
  the headset on and accept the USB debugging prompt with "always allow".

The `status` command reports where the bridge is, including when the headset is
waiting for that approval. Set `"adb_bridge": false` to manage it yourself:

```sh
adb reverse tcp:9001 tcp:9001
```

Port 9000 cannot be used: the Quest refuses to bind it.

If no frame arrives for 200 ms (the cable was pulled, or the headset paused the
app because nobody is wearing it), the module treats both controllers as
untracked and releases every button.

## Model `viam:quest:controller-pose-tracker`

**API:** `rdk:component:pose_tracker`

Reports the bodies `left` and `right`. A controller that is not tracked is left
out of the result.

Poses are in millimeters and Viam's axes, in the component's own frame:

| | Quest (OpenXR) | Reported |
|---|---|---|
| Units | meters | millimeters |
| X | right | forward |
| Y | up | left |
| Z | towards the user | up |

Give the component a `frame` so consumers can rotate its poses into `world`.
"Forward" is wherever the headset's play space faces, so the frame's orientation
is where that gets lined up with the robot.

```json
{
  "name": "quest-poses",
  "api": "rdk:component:pose_tracker",
  "model": "viam:quest:controller-pose-tracker",
  "attributes": {},
  "frame": { "parent": "world" }
}
```

## Model `viam:quest:controller-input`

**API:** `rdk:component:input_controller`

One component per controller.

```json
{
  "name": "quest-right",
  "api": "rdk:component:input_controller",
  "model": "viam:quest:controller-input",
  "attributes": { "hand": "right" }
}
```

| Control | Quest input | Values |
|---|---|---|
| `AbsoluteX` | Thumbstick left/right | -1 to 1 |
| `AbsoluteY` | Thumbstick down/up | -1 to 1 |
| `AbsoluteZ` | Index trigger | 0 to 1 |
| `AbsoluteRZ` | Side grip | 0 to 1 |
| `ButtonLT` | Grip squeezed (pressed above 0.6, released below 0.4) | 0 or 1 |
| `ButtonRT` | Trigger pulled (same thresholds) | 0 or 1 |
| `ButtonSouth` | A (right) or X (left) | 0 or 1 |
| `ButtonNorth` | B (right) or Y (left) | 0 or 1 |
| `ButtonMenu` | Menu button | 0 or 1 |

## Optional teleop and gripper link

`viam:teleop:clutch` moves an arm from a pose tracker, but something has to tell
it when to start and stop, and it does not drive a gripper for pose-tracker
hands. These optional attributes on `controller-input` cover both. All motion
logic stays in the teleop service; the link only forwards the grip and trigger.

```json
{
  "name": "quest-right",
  "api": "rdk:component:input_controller",
  "model": "viam:quest:controller-input",
  "attributes": {
    "hand": "right",
    "teleop_service": "teleop-clutch",
    "teleop_pair": "right",
    "gripper": "right-gripper",
    "gripper_mode": "command",
    "gripper_command": { "set": "$steps" },
    "gripper_range": 850
  }
}
```

| Name | Type | Default | Description |
|---|---|---|---|
| `teleop_service` | string | none | Service sent `{"command": "start", "pair": ...}` when the grip is squeezed and `{"command": "stop", "pair": ...}` when it is released. |
| `teleop_pair` | string | the hand | Pair name sent with start and stop. |
| `gripper` | string | none | Gripper driven by the trigger. |
| `gripper_mode` | string | `open_close` | `open_close` calls `Grab` when the trigger passes 0.6 and `Open` below 0.4. `command` sends `gripper_command` so the gripper follows the trigger. |
| `gripper_command` | object | none | DoCommand template for `command` mode. `"$steps"` becomes `round(opening / 100 × gripper_range)` and `"$pct"` the opening percentage, where 100 is fully open (trigger released). |
| `gripper_range` | float | `850` | Value of `$steps` when fully open. |
| `gripper_invert` | bool | `false` | Flip the opening, for grippers whose largest value is closed. |
| `gripper_requires_grip` | bool | `true` | Only drive the gripper while the grip is held. Set to `false` to use the trigger at any time; the arm still needs the grip. |

How it behaves:

- The grip is a deadman's switch. The gripper is only commanded while the grip is
  held, at most 30 times a second.
- With `gripper_requires_grip` set to `false`, the gripper follows the trigger
  whenever the controller is tracked. If tracking or the stream is lost, it holds
  its last position instead of opening.
- If the stream goes stale, the grip counts as released and `stop` is sent.
- A refused `start` (usually because the hand is not tracked yet) is retried five
  times, then dropped until the grip is squeezed again.
- If the teleop service ends the session by itself, for example on lost tracking,
  release and squeeze the grip again to restart.

With the link configured, `status` also reports `teleop_engaged`,
`gripper_opening_pct` and `link_last_error`.

## Attributes

Both models take the same optional connection attributes. Components with the
same host and port share one connection.

| Name | Type | Default | Description |
|---|---|---|---|
| `port` | int | `9001` | TCP port to listen on. |
| `host` | string | `127.0.0.1` | Address to listen on. |
| `stale_after_ms` | int | `200` | How long without a frame before the controllers count as untracked and released. |
| `adb_bridge` | bool | `true` | Keep `adb reverse` set up and start the Quest app on the headset. |
| `adb_path` | string | found automatically | Path to `adb`, when it is not on the PATH or in a usual location. |
| `keep_headset_awake_while_in_use` | bool | `false` | Hold the headset awake while the controllers are in use, so it can sit on a desk. See below. |
| `headset_sleep_after_idle_minutes` | number | `5` | How long the controllers can be idle before the headset is allowed to sleep again. |
| `hand` | string | required | Input controller only: `left` or `right`. |

## Using the controllers with the headset off

A Quest goes to sleep a few seconds after you take it off, and the controller
stream stops with it. To teleoperate with the headset sitting on a desk or a
mount, set `"keep_headset_awake_while_in_use": true` on every Quest component
(components that share a connection share this setting, and the first one to
start decides it). This needs adb, the same as the bridge.

- While data is arriving and a controller is being pressed or moved, the module
  tells the headset to behave as if it is being worn.
- After `headset_sleep_after_idle_minutes` with no presses and no movement, it
  hands control back to the headset's wear sensor, and the headset sleeps within
  about 30 seconds. This matters for charging: an awake headset can use more
  power than a USB port supplies (a USB-A port gives 4.5 W), so it only gains
  charge while asleep.
- To start again, wake the headset: press its power button, put it on for a
  moment, or send `{"command": "wake_headset"}`. The module holds it awake as soon
  as data arrives.

The headset tracks the controllers with its own cameras, so keep it still and
facing where your hands will be.

## DoCommand

Both models answer `{"command": "status"}` with the connection state:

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

`adb_bridge` is one of: `receiving data`, `port bridged, waiting for the Quest
app to send data`, `no headset connected over USB`, `headset is waiting for
approval: put it on and accept the USB debugging prompt`, `adb not found: install
adb or set adb_path`, or `off`.

`headset_keep_awake` is one of: `holding the headset awake`, `headset may sleep:
controllers idle`, `no headset reachable over adb`, or `off`.

With `keep_headset_awake_while_in_use` set, both models also take
`{"command": "wake_headset"}`, which wakes a sleeping headset and holds it awake,
and `{"command": "sleep_headset"}`, which lets it sleep without waiting for the
idle time. Both return the status.

## Example: two arms through `viam:teleop:clutch`

[`examples/two-arm-rig-quest-with-teleop-clutch.json`](examples/two-arm-rig-quest-with-teleop-clutch.json)
is what to add to a machine that already has two arms and grippers: the pose
tracker, an input controller per hand linked to a clutch service, and the clutch
service with a pair per arm. It is written for a rig with a uFactory gripper on
the right (range 850) and a Robotiq on the left (range 255, inverted), and starts
with a low speed cap.

Before using it:

- Install `adb` on the machine the Quest is plugged into, and approve that
  machine on the headset the first time.
- Make sure no other teleop service can drive the same arms at the same time.
- Set the yaw in the pose tracker's `frame` so pushing a controller forward moves
  the arm forward.

## Development

```sh
make test
make bin/quest
```

With a Quest plugged in, `QUEST_LIVE_ADB=1 go test -run TestLiveAdbBridge -v .`
checks the adb bridge against the real headset.

`cmd/print-quest-state` connects to a running `viam-server` and prints the poses
and active controls a few times a second, which is a quick check without an arm:

```sh
go run ./cmd/print-quest-state -address localhost:8085
```

Add `-arm <name>` to also print an arm's end position, to watch teleop move it.
