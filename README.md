# quest

A Viam module that exposes Meta Quest controllers as standard Viam components.
It is fed by the [Quest Godot app](https://github.com/viam-labs/quest-godot-app),
which sends controller poses and button state over USB.

The module knows nothing about arms or teleoperation. It only reports where the
controllers are and what is pressed, so any service that reads a pose tracker or
an input controller can use it, for example [`viam:teleop:clutch`](https://github.com/viam-modules/teleop).

## Requires the Quest Godot app

This module does nothing without the app running on the headset. Build and
install it from [viam-labs/quest-godot-app](https://github.com/viam-labs/quest-godot-app);
its README covers the Android setup, installing the APK, and the format of the
stream this module reads.

## How the data arrives

The Quest app connects to `127.0.0.1:9001` on the headset and writes one JSON
line per rendered frame (about 72 a second). `adb reverse` bridges that port
over the USB-C cable to the machine running `viam-server`, where this module
listens:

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

## Attributes

Both models take the same optional connection attributes. Components with the
same host and port share one connection.

| Name | Type | Default | Description |
|---|---|---|---|
| `port` | int | `9001` | TCP port to listen on. |
| `host` | string | `127.0.0.1` | Address to listen on. |
| `stale_after_ms` | int | `200` | How long without a frame before the controllers count as untracked and released. |
| `hand` | string | required | Input controller only: `left` or `right`. |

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
  "right_tracked": true
}
```

## Development

```sh
make test
make bin/quest
```

`cmd/print-quest-state` connects to a running `viam-server` and prints the poses
and active controls a few times a second, which is a quick check without an arm:

```sh
go run ./cmd/print-quest-state -address localhost:8085
```
