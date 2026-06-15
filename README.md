threecchi
=========

A minimal S3-compatible storage server for testing and very small
deployments. Mount a directory into the container and it is served via S3.


Build and run
-------------

In a container:

    podman build -t threecchi .
    podman run --rm -p 9000:9000 -v /path/to/data:/data threecchi

Or on the host:

    go build ./cmd/threecchi
    ./threecchi -data /path/to/data

Verify:

    $ curl -i http://localhost:9000/some-bucket/some-key


Flags
-----

General operation:
    -listen :9000         listen address
    -data /data           directory to serve
    -anonymous            disable auth, accept every request unsigned
    -version              print version and exit

Feature flags:
    -min-part-size BYTES  minimum non-final multipart part size (default 5 MiB)
    -fake-sse             accept and echo x-amz-server-side-encryption without
                          encrypting (instead of refusing requests to encrypt)


Configuration
-------------

API keys and config live in their own database (.threecchi/state.db), kept
apart from the rebuildable object-metadata cache so they survive a cache
reset. The management subcommands take the same -data directory as the server.

Recognized config values:

    region      region name reported by certain API calls (default: us-east-1)

Reading/writing Config values:

    threecchi config set  -data /data region eu-west-1
    threecchi config get  -data /data region
    threecchi config list -data /data

API keys with read/write scopes (regular expressions matched against the
"bucket/key" resource path; -read and -write are repeatable):

    threecchi key add -data /data -read 'photos(/.*)?' -write 'photos/uploads/.*'
    threecchi key add -data /data -id MYKEY -secret SECRET -read '.*'
    threecchi key list -data /data
    threecchi key rm   -data /data ACCESS_KEY_ID

Credentials are generated when -id/-secret are omitted and printed once.

For listing bucket contents, a read scope must match the name of the bucket
without the trailing slash.

For listing all buckets, a read scope must match the empty string.


Development
-----------

    go test ./...
    go vet ./...
    staticcheck ./...
