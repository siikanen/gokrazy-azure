// fakevault stands in for IMDS and Azure Key Vault in a QEMU boot check: it
// serves a kvfake vault, for the token kvfake.Token, whose keys and secrets
// live in the -state file, and whose VM user data is the -user-data file.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/siikanen/gokrazy-azure/keyvault/kvfake"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18444", "address to serve on")
	stateFile := flag.String("state", "", "the vault's keys and secrets; an empty vault when missing, rewritten (mode 0600) on every change")
	userDataFile := flag.String("user-data", "", "a file whose bytes are the VM's user data; none when not given")
	flag.Parse()
	if *stateFile == "" {
		log.Fatal("fakevault: -state is required")
	}
	f, err := load(*stateFile)
	if err != nil {
		log.Fatalf("fakevault: %v", err)
	}
	if *userDataFile != "" {
		data, err := os.ReadFile(*userDataFile)
		if err != nil {
			log.Fatalf("fakevault: %v", err)
		}
		f.SetUserData(data)
	}
	var mu sync.Mutex
	f.OnChange(func() {
		// One save at a time, so the last save holds the newest state.
		mu.Lock()
		defer mu.Unlock()
		if err := save(f, *stateFile); err != nil {
			log.Printf("fakevault: saving state: %v", err)
		}
	})
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("fakevault: %v", err)
	}
	fmt.Printf("fakevault: listening on %s\n", ln.Addr())
	log.Fatal(http.Serve(ln, f))
}

// load restores the vault in path, or returns an empty one when path does
// not exist.
func load(path string) (*kvfake.Fake, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return kvfake.Empty(), nil
	}
	if err != nil {
		return nil, err
	}
	f, err := kvfake.Restore(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, nil
}

// save writes f's snapshot to a temporary file beside path, with mode 0600,
// and renames it to path.
func save(f *kvfake.Fake, path string) error {
	data, err := f.Snapshot()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly once renamed
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
