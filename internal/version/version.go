package main

const (
	version  = "0.3.0"
	codename = "Katachi"
)

// versionString is the human-readable form, e.g. `0.1.0 "Hina"`.
func versionString() string {
	return version + ` "` + codename + `"`
}

// serverHeader identifies threecchi in the HTTP Server response header.
const serverHeader = "threecchi/" + version
