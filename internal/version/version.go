package version

const (
	// Version is the release number reported by the server and CLI.
	Version  = "0.3.0"
	codename = "Katachi"
)

// String is the human-readable form, e.g. `0.1.0 "Hina"`.
func String() string {
	return Version + ` "` + codename + `"`
}

// ServerHeader identifies threecchi in the HTTP Server response header.
const ServerHeader = "threecchi/" + Version
