// threecchi is a minimal S3-compatible storage server.
package main

import (
	"crypto/rand"
	"encoding/xml"
	"flag"
	"log"
	"net/http"
	"time"
)

type apiError struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource"`
	RequestID string   `xml:"RequestId"`
}

func writeAPIError(w http.ResponseWriter, status int, code, message, resource string) {
	id := rand.Text()
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("X-Amz-Request-Id", id)
	w.WriteHeader(status)
	w.Write([]byte(xml.Header))
	xml.NewEncoder(w).Encode(apiError{Code: code, Message: message, Resource: resource, RequestID: id})
}

func newHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusNotImplemented, "NotImplemented",
			"threecchi does not implement this operation yet", r.URL.Path)
	})
}

func main() {
	listen := flag.String("listen", ":9000", "listen address")
	data := flag.String("data", "/data", "directory to serve")
	flag.Parse()

	log.Printf("threecchi: serving %s on %s", *data, *listen)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           newHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}
