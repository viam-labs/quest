// Command print-quest-state connects to a running viam-server and prints what the
// Quest pose tracker and input controllers report, a few times a second. It is a
// quick way to check the module without an arm or a teleop service.
//
//	go run ./cmd/print-quest-state -address localhost:8085
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"time"

	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/components/input"
	"go.viam.com/rdk/components/posetracker"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/robot/client"
)

func main() {
	address := flag.String("address", "localhost:8085", "viam-server address")
	tracker := flag.String("pose-tracker", "quest-poses", "pose tracker component name")
	controllers := flag.String("controllers", "quest-left,quest-right", "input controller component names")
	armName := flag.String("arm", "", "optional arm whose end position is printed too, to watch teleop move it")
	interval := flag.Duration("interval", 250*time.Millisecond, "how often to print")
	count := flag.Int("count", 0, "stop after this many prints (0 = until interrupted)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	logger := logging.NewLogger("print-quest-state")
	logger.SetLevel(logging.WARN)

	machine, err := client.New(ctx, *address, logger)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connecting:", err)
		os.Exit(1)
	}
	defer machine.Close(ctx)

	poseTracker, err := posetracker.FromProvider(machine, *tracker)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	inputs := map[string]input.Controller{}
	for _, name := range strings.Split(*controllers, ",") {
		controller, err := input.FromProvider(machine, name)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		inputs[name] = controller
	}

	var followerArm arm.Arm
	if *armName != "" {
		followerArm, err = arm.FromProvider(machine, *armName)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for printed := 0; *count == 0 || printed < *count; printed++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		poses, err := poseTracker.Poses(ctx, nil, nil)
		if err != nil {
			fmt.Println("poses error:", err)
			continue
		}
		var line []string
		for _, body := range []string{"left", "right"} {
			pose, ok := poses[body]
			if !ok {
				line = append(line, fmt.Sprintf("%-5s untracked", body))
				continue
			}
			p, o := pose.Pose().Point(), pose.Pose().Orientation().OrientationVectorDegrees()
			line = append(line, fmt.Sprintf("%-5s mm(%5.0f %5.0f %5.0f) ov(%5.2f %5.2f %5.2f th %4.0f)",
				body, p.X, p.Y, p.Z, o.OX, o.OY, o.OZ, o.Theta))
		}
		names := make([]string, 0, len(inputs))
		for name := range inputs {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			events, err := inputs[name].Events(ctx, nil)
			if err != nil {
				line = append(line, name+" error: "+err.Error())
				continue
			}
			var active []string
			for control, event := range events {
				if event.Value != 0 {
					active = append(active, fmt.Sprintf("%s=%.2f", control, event.Value))
				}
			}
			sort.Strings(active)
			line = append(line, fmt.Sprintf("%s[%s]", name, strings.Join(active, " ")))
		}
		if followerArm != nil {
			end, err := followerArm.EndPosition(ctx, nil)
			if err != nil {
				line = append(line, *armName+" error: "+err.Error())
			} else {
				p := end.Point()
				line = append(line, fmt.Sprintf("%s end mm(%5.0f %5.0f %5.0f)", *armName, p.X, p.Y, p.Z))
			}
		}
		fmt.Println(strings.Join(line, " | "))
	}
}
