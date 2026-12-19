// fakemonitor stands in for IMDS and the Logs Ingestion API in the QEMU boot
// check of an image that runs logship with -dcr=dcr-test: it hands out the
// token "fake" and appends each record it accepts, for any stream,
// to -out as one JSON line.
package main

import (
	"compress/gzip"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:18443", "address to serve on")
	out := flag.String("out", "", "file to append records to")
	flag.Parse()
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex

	http.HandleFunc("GET /metadata/identity/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata") != "true" {
			http.Error(w, "Metadata: true required", http.StatusBadRequest)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{
			"access_token": "fake",
			"expires_on":   strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10),
		})
	})
	http.HandleFunc("POST /dataCollectionRules/dcr-test/streams/{stream}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake" {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var recs []json.RawMessage
		if err := json.NewDecoder(zr).Decode(&recs); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, rec := range recs {
			f.Write(append(rec, '\n'))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	log.Fatal(http.ListenAndServe(*listen, nil))
}
