// threecchi is a minimal S3-compatible storage server.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	listen := flag.String("listen", ":9000", "listen address")
	data := flag.String("data", "/data", "directory to serve")
	flag.Parse()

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

	log.Printf("threecchi: serving %s on %s", *data, *listen)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           newServer(*data, st),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
