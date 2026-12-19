// logship receives gokrazy's remote syslog on 127.0.0.1:5514 and sends
// every line to Azure Monitor's Logs Ingestion API, authenticated as the
// VM's managed identity. Started as root, it runs itself again as uid 2003.
// Without -endpoint it takes the endpoint and DCR from the VM's user data.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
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
	fs.StringVar(&c.endpoint, "endpoint", "", "the DCR's logs ingestion URL; none means take it from user data")
	fs.StringVar(&c.dcr, "dcr", "", "the DCR's immutable id, dcr-…")
	fs.StringVar(&c.stream, "stream", "", "the DCR's input stream, Custom-…_CL")
	fs.StringVar(&c.clientID, "client-id", "", "the managed identity's client id, if the VM has several")
	fs.StringVar(&c.imds, "imds-url", imds.DefaultURL, "test only: the instance metadata service")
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
	if os.Getenv("LOGSHIP_DROPPED") != "1" {
		if line := beforeDrop(c, imds.OnAzure("/")); line != "" {
			kmsg.Print(line)
			os.Exit(125)
		}
		os.Exit(runDropped())
	}
	kmsg.SetFile(os.NewFile(3, "kmsg")) // from runDropped: uid 2003 may not open /dev/kmsg
	if c.endpoint == "" {
		hc := &http.Client{Timeout: 10 * time.Second}
		data := waitUserData(func(ctx context.Context) ([]byte, error) { return imds.UserData(ctx, c.imds, hc) },
			time.Sleep, time.Now, func(l string) { kmsg.Print(l) })
		var line string
		if c, line = settle(c, data); line != "" {
			kmsg.Print(line)
			os.Exit(125)
		}
	}
	run(c)
}

// beforeDrop returns the line to stop with before dropping privileges, or
// "" to go on: without -endpoint, only an Azure VM (or a test metadata
// service) has user data to take one from.
func beforeDrop(c config, onAzure bool) string {
	if c.endpoint == "" && !onAzure && c.imds == imds.DefaultURL {
		return "logship: no endpoint and not on Azure, not shipping"
	}
	return ""
}

// waitUserData calls fetch every 5 s until it succeeds and returns what it
// got, logging its error at most once a minute.
func waitUserData(fetch func(context.Context) ([]byte, error), sleep func(time.Duration), now func() time.Time, logf func(string)) []byte {
	var logged time.Time
	for {
		data, err := fetch(context.Background())
		if err == nil {
			return data
		}
		if t := now(); logged.IsZero() || t.Sub(logged) >= time.Minute {
			logf("logship: user data: " + err.Error())
			logged = t
		}
		sleep(5 * time.Second)
	}
}

// settle applies the user data to c (given without -endpoint) and returns
// the config to ship with, or the line to stop with.
func settle(c config, data []byte) (config, string) {
	c, err := fromUserData(c, data)
	switch {
	case err != nil:
		return c, "logship: user data: " + err.Error() + ", not shipping"
	case c.endpoint == "":
		return c, "logship: no endpoint, not shipping"
	case c.stream == "":
		return c, "logship: logs in user data need -stream"
	}
	return c, ""
}

// fromUserData fills endpoint and dcr from the "logs" object of the VM's
// user data, and clientID from "identity_client_id" when -client-id was not
// given. Data without "logs" leaves c as it is.
func fromUserData(c config, data []byte) (config, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return c, nil
	}
	if data[0] != '{' {
		return c, errors.New("not a JSON object")
	}
	var ud struct {
		Logs *struct {
			Endpoint string `json:"endpoint"`
			DCR      string `json:"dcr"`
		} `json:"logs"`
		IdentityClientID string `json:"identity_client_id"`
	}
	if err := json.Unmarshal(data, &ud); err != nil {
		return c, err
	}
	if ud.Logs == nil {
		return c, nil
	}
	if !strings.HasPrefix(ud.Logs.Endpoint, "https://") {
		return c, fmt.Errorf("logs: endpoint %q does not start https://", ud.Logs.Endpoint)
	}
	if ud.Logs.DCR == "" {
		return c, errors.New("logs: no dcr")
	}
	c.endpoint, c.dcr = ud.Logs.Endpoint, ud.Logs.DCR
	if c.clientID == "" {
		c.clientID = ud.IdentityClientID
	}
	return c, nil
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
