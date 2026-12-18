// logship receives gokrazy's remote syslog on 127.0.0.1:5514 and sends
// every line to Azure Monitor's Logs Ingestion API, authenticated as the
// VM's managed identity. Started as root, it runs itself again as uid 2003.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
	"github.com/siikanen/gokrazy-azure/kmsg"
	"github.com/siikanen/gokrazy-azure/logship"
	"github.com/siikanen/gokrazy-azure/privdrop"
)

const (
	uid    = 2003
	listen = "127.0.0.1:5514"
)

type config struct{ endpoint, dcr, stream, clientID, imds string }

func parseFlags(args []string) (config, error) {
	var c config
	fs := flag.NewFlagSet("logship", flag.ContinueOnError)
	fs.StringVar(&c.endpoint, "endpoint", "", "the DCR's logs ingestion URL; none means don't ship")
	fs.StringVar(&c.dcr, "dcr", "", "the DCR's immutable id, dcr-…")
	fs.StringVar(&c.stream, "stream", "", "the DCR's input stream, Custom-…_CL")
	fs.StringVar(&c.clientID, "client-id", "", "the managed identity's client id, if the VM has several")
	fs.StringVar(&c.imds, "imds-url", "http://169.254.169.254", "test only: the instance metadata service")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.endpoint != "" && (c.dcr == "" || c.stream == "") {
		return c, errors.New("-endpoint needs -dcr and -stream")
	}
	return c, nil
}

func main() {
	c, err := parseFlags(os.Args[1:])
	if err != nil {
		kmsg.Print("logship: " + err.Error())
		os.Exit(125) // a bad baked-in flag stays bad: don't restart
	}
	if c.endpoint == "" {
		kmsg.Print("logship: no endpoint, not shipping")
		os.Exit(125)
	}
	if os.Getenv("LOGSHIP_DROPPED") != "1" {
		os.Exit(runDropped())
	}
	kmsg.SetFile(os.NewFile(3, "kmsg")) // from runDropped: uid 2003 may not open /dev/kmsg
	run(c)
}

// runDropped runs this program again as uid 2003 and returns its exit status.
func runDropped() int {
	k, err := os.OpenFile("/dev/kmsg", os.O_WRONLY, 0)
	if err != nil {
		kmsg.Print("logship: " + err.Error())
		return 1
	}
	cmd := exec.Command("/proc/self/exe", os.Args[1:]...)
	cmd.Env = append(os.Environ(), "LOGSHIP_DROPPED=1")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{k} // fd 3
	cmd.SysProcAttr = privdrop.SysProcAttr(uid)
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		kmsg.Print("logship: " + err.Error())
		return 1
	}
	return cmd.ProcessState.ExitCode()
}

func run(c config) {
	conn, err := net.ListenPacket("udp", listen)
	if err != nil {
		kmsg.Print("logship: " + err.Error())
		os.Exit(1)
	}
	kmsg.Print(fmt.Sprintf("logship: listening on %s (uid %d)", listen, os.Getuid()))

	b := logship.NewBuffer(20000)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				kmsg.Print("logship: " + err.Error())
				os.Exit(1)
			}
			b.Add(logship.Parse(buf[:n], time.Now()))
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	hc := &http.Client{Timeout: 30 * time.Second}
	client := &logship.Client{
		Endpoint: c.endpoint, DCR: c.dcr, Stream: c.stream, HTTP: hc,
		Tokens: &imds.TokenSource{IMDS: c.imds, Resource: imds.ResourceMonitor, ClientID: c.clientID, HTTP: hc, Now: time.Now},
	}
	sleep := func(ctx context.Context, d time.Duration) {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}
	logship.Ship(ctx, b, client, 5*time.Second, sleep, func(l string) { kmsg.Print(l) })
}
