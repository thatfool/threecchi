// threecchi is a minimal S3-compatible storage server.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	listen := flag.String("listen", ":9000", "listen address")
	data := flag.String("data", "/data", "directory to serve")
	minPart := flag.Int64("min-part-size", defaultMinPartSize,
		"minimum non-final multipart part size in bytes (0 disables, like real S3 enforces 5 MiB)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("threecchi " + versionString())
		return
	}

	fi, err := os.Stat(*data)
	if err != nil {
		log.Fatal(err)
	}
	if !fi.IsDir() {
		log.Fatalf("%s is not a directory", *data)
	}

	st, err := openStore(*data)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	if err := st.reconcile(); err != nil {
		log.Fatal(err)
	}

	handler := newServer(*data, st)
	handler.minPartSize = *minPart

	log.Printf("threecchi %s: serving %s on %s", versionString(), *data, *listen)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
