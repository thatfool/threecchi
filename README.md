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

    go build
    ./threecchi -data /path/to/data

Verify:

    $ curl -i http://localhost:9000/some-bucket/some-key


Flags
-----

General operation:
    -listen :9000         listen address
    -data /data           directory to serve
    -version              print version and exit

Feature flags:
    -min-part-size BYTES  minimum non-final multipart part size (default 5 MiB)


Development
-----------

    go test ./...
    go vet ./...
    staticcheck ./...
