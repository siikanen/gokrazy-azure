package imds

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// azureAssetTag is the DMI chassis asset tag of every Azure VM. cloud-init
// uses the same value to detect Azure. A Hyper-V VM elsewhere (or QEMU's
// Hyper-V emulation) does not carry it.
const azureAssetTag = "7783-7084-3265-9085-8269-3286-77"

// OnAzure reports whether the machine whose filesystem root is root ("/")
// is an Azure VM, by its DMI chassis asset tag.
func OnAzure(root string) bool {
	b, err := os.ReadFile(filepath.Join(root, "sys/class/dmi/id/chassis_asset_tag"))
	return err == nil && strings.TrimSpace(string(b)) == azureAssetTag
}

// maxInstanceDoc caps how much of the compute metadata document is read.
const maxInstanceDoc = 1 << 20

// UserData returns the VM's user data, decoded; nil when the VM has none.
// base "" means DefaultURL; hc nil means a client with a 10 s timeout.
//
// It asks for the whole compute document rather than its userData leaf,
// because what the leaf answers for a VM without user data is not documented.
func UserData(ctx context.Context, base string, hc *http.Client) ([]byte, error) {
	if base == "" {
		base = DefaultURL
	}
	if hc == nil {
		hc = defaultHTTP
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/metadata/instance/compute?api-version=2021-01-01&format=json", nil)
	if err != nil {
		return nil, fmt.Errorf("imds user data: %w", err)
	}
	req.Header.Set("Metadata", "true")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("imds user data: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("imds user data: %s: %s", resp.Status, body)
	}
	var doc struct {
		UserData string `json:"userData"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxInstanceDoc)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("imds user data: %w", err)
	}
	if doc.UserData == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(doc.UserData)
	if err != nil {
		return nil, fmt.Errorf("imds user data: %w", err)
	}
	return b, nil
}
