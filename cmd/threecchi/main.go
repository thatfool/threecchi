// threecchi is a minimal S3-compatible storage server.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"codeberg.org/snokatt/threecchi/internal/server"
	"codeberg.org/snokatt/threecchi/internal/store"
	"codeberg.org/snokatt/threecchi/internal/version"
)

func main() {
	// management subcommands run instead of the server
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "key":
			keyCmd(os.Args[2:])
			return
		case "config":
			configCmd(os.Args[2:])
			return
		}
	}
	runServer()
}

func runServer() {
	debugTest := false
	args := os.Args[1:]
	if len(args) > 1 {
		if args[0] == "debug-test-server-start" {
			args = args[1:]
			debugTest = true
		}
	}
	fs := flag.NewFlagSet("", flag.ExitOnError)
	listen := fs.String("listen", ":9000", "listen address")
	data := fs.String("data", "/data", "directory to serve")
	minPart := fs.Int64("min-part-size", server.DefaultMinPartSize,
		"minimum non-final multipart part size in bytes (0 disables, like real S3 enforces 5 MiB)")
	anonymous := fs.Bool("anonymous", false, "disable SigV4 auth and accept every request unsigned (development only)")
	fakeSSE := fs.Bool("fake-sse", false, "accept and echo x-amz-server-side-encryption WITHOUT encrypting")
	showVersion := fs.Bool("version", false, "print version and exit")
	fs.Parse(args)

	if *showVersion {
		fmt.Println("threecchi " + version.String())
		return
	}

	fi, err := os.Stat(*data)
	if err != nil {
		log.Fatal(err)
	}
	if !fi.IsDir() {
		log.Fatalf("%s is not a directory", *data)
	}

	st, err := store.Open(*data)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	if err := st.Reconcile(); err != nil {
		log.Fatal(err)
	}

	handler, region := server.New(*data, st, server.Options{
		MinPartSize: *minPart,
		Anonymous:   *anonymous,
		FakeSSE:     *fakeSSE,
	})

	if *anonymous {
		log.Print("threecchi: WARNING anonymous mode, all requests accepted unsigned")
	}
	if *fakeSSE {
		log.Print("threecchi: WARNING fake-sse mode, encryption headers are echoed but nothing is encrypted")
	}
	log.Printf("threecchi %s: serving %s on %s (region %s)", version.String(), *data, *listen, region)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if debugTest {
		fmt.Println("threecchi: exiting, as requested")
		return
	}
	log.Fatal(srv.ListenAndServe())
}
