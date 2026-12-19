// Azureready tells Azure the VM has booted (the "ready" report). A
// generalized image must send it, or Azure reboots the VM when provisioning
// times out. On other images cloud-init or the Azure Linux agent sends this
// report; azureready sends only the report and runs no extensions or remote
// commands.
//
// It retries until the network is up, reports once per boot and exits. It
// also exits on a machine that is not an Azure VM, such as the QEMU boot
// checks. Each outcome goes to the kernel log, so a successful report on the
// serial console also proves the VM got an address and a route.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
	"github.com/siikanen/gokrazy-azure/kmsg"
)

// gokrazy restarts a service that exits, unless its exit status is 125.
const doNotRestart = 125

// retryEvery is the pause between attempts to report ready.
const retryEvery = 5 * time.Second

func main() {
	if !imds.OnAzure("/") {
		kmsg.Print("azureready: not an Azure VM, nothing to report")
		os.Exit(doNotRestart)
	}
	// No proxy: the WireServer is only reachable directly.
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{}}
	start := time.Now()
	for attempt := 1; ; attempt++ {
		gs, err := ReportReady(context.Background(), client, wireServer)
		if err == nil {
			kmsg.Print(fmt.Sprintf("azureready: reported ready to Azure (incarnation %s, attempt %d, after %s)",
				gs.Incarnation, attempt, time.Since(start).Round(time.Second)))
			os.Exit(doNotRestart)
		}
		// Log the first failure, then every 12th: one line a minute.
		if attempt == 1 || attempt%12 == 0 {
			kmsg.Print(fmt.Sprintf("azureready: attempt %d failed, retrying every %s: %v", attempt, retryEvery, err))
		}
		time.Sleep(retryEvery)
	}
}
