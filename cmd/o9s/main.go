// Command o9s is a terminal UI for OpenStack that puts resource
// dependencies first.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/tui"
)

var version = "dev"

func main() {
	var (
		cloudName = flag.String("cloud", "", "cloud from clouds.yaml (default: $OS_CLOUD, else OS_* variables from an openrc)")
		region    = flag.String("region", "", "region override")
		refresh   = flag.Duration("refresh", 15*time.Second, "auto-refresh interval for the current list")
		demo      = flag.Bool("demo", false, "run against a built-in fake cloud (no credentials needed)")
		readOnly  = flag.Bool("readonly", false, "disable all actions; deletes become dry runs")
		showVer   = flag.Bool("version", false, "print version and exit")
	)
	flag.StringVar(cloudName, "os-cloud", "", "alias for --cloud")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "o9s – a terminal UI for OpenStack that puts dependencies first\n\nUsage: o9s [flags]\n\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nAuthentication: --cloud/OS_CLOUD (clouds.yaml) or source an openrc file first.\n")
	}
	flag.Parse()
	if *showVer {
		fmt.Println("o9s", version)
		return
	}
	if err := run(*cloudName, *region, *refresh, *demo, *readOnly); err != nil {
		fmt.Fprintln(os.Stderr, "o9s:", err)
		os.Exit(1)
	}
}

func run(cloudName, region string, refresh time.Duration, demo, readOnly bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var (
		sess *cloud.Session
		err  error
	)
	if demo {
		fc := fakecloud.New(fakecloud.Options{Admin: true})
		defer fc.Close()
		sess, err = fc.Session(ctx)
	} else {
		sess, err = cloud.Connect(ctx, cloud.Options{Cloud: cloudName, Region: region})
	}
	if err != nil {
		return err
	}
	return tui.Run(sess, tui.Options{Refresh: refresh, ToastTTL: 4 * time.Second, ReadOnly: readOnly})
}
