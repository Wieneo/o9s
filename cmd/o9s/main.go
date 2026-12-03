// Command o9s is a k9s-style terminal UI for OpenStack.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/Wieneo/o9s/internal/cloud"
	"github.com/Wieneo/o9s/internal/fakecloud"
	"github.com/Wieneo/o9s/internal/ui"
)

var version = "dev"

func main() {
	var (
		cloudName = flag.String("cloud", "", "cloud from clouds.yaml (default: $OS_CLOUD, else OS_* variables from an openrc)")
		region    = flag.String("region", "", "region override")
		readOnly  = flag.Bool("readonly", false, "disable all actions that change resources")
		refresh   = flag.Duration("refresh", 15*time.Second, "auto-refresh interval for tables")
		start     = flag.String("command", "servers", "initial view, e.g. lb, servers, amphorae, \"fip 10.0\"")
		demo      = flag.Bool("demo", false, "run against a built-in fake cloud (no credentials needed, safe to try actions)")
		showVer   = flag.Bool("version", false, "print version and exit")
	)
	flag.StringVar(cloudName, "os-cloud", "", "alias for --cloud")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "o9s – a k9s-style terminal UI for OpenStack\n\nUsage: o9s [flags]\n\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nAuthentication: --cloud/OS_CLOUD (clouds.yaml) or source an openrc file first.\n")
	}
	flag.Parse()
	if *showVer {
		fmt.Println("o9s", version)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	connect := func(ctx context.Context, name string) (*cloud.Session, error) {
		return cloud.Connect(ctx, cloud.Options{Cloud: name, Region: *region})
	}
	var (
		sess *cloud.Session
		err  error
	)
	if *demo {
		fc := fakecloud.New(fakecloud.Options{Admin: true})
		defer fc.Close()
		sess, err = fc.Session(ctx)
		connect = nil
	} else {
		sess, err = connect(ctx, *cloudName)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "o9s:", err)
		os.Exit(1)
	}

	app := ui.New(sess, ui.Options{
		ReadOnly: *readOnly,
		Refresh:  *refresh,
		Start:    *start,
		Version:  version,
		Connect:  connect,
	})
	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "o9s:", err)
		os.Exit(1)
	}
}
