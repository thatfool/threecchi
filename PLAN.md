threecchi
=========

The goal of this repository is a minimal implementation of an S3 compatible storage backend. The intended usage is testing and very small scale deployments. Start a
container mounted with some directory, and that location is served via S3.


Must Support
------------

- Configuration through CLI and stored in database
    - API key with bucket/object scope (regular expressions for read/write)
    - Host name (needed for virtual hosted style URLs)
- Creating buckets
- Deleting buckets
- Listing buckets
- Listing content of buckets (ListObjects v1 and v2 both)
- Creating objects
- Deleting objects (including batch deleting)
- Fetching objects
- Copying objects
- Multipart uploads
- Ranged GET
- Metadata-only (HEAD) requests for buckets and objects
- Folders inside buckets
- SigV4 (pay attention to streaming variants)
- aws-chunked payloads with trailers
- Proper XML error responses
- Correct ETag semantics
- Virtual hosted style URLs (if host name is configured)
- Correct error handling for features that aren't available (not just 404)
- Conditional requests (both read and write)
    - Never silently ignore an unimplemented conditional!
- Presigned URL expiry enforcement
- "Free" APIs like GetBucketLocation where we can get by just returning a string


Not in Scope Now (but maybe later, depending on testing)
----------------

- ACLs beyond the regular expressions mentioned above
- IAM policies
- Versioning
- Lifecycle rules
- Server-side encryption (would need a whole load of KMS integration and such, and users can still get encryption at rest by using an encrypted volume)
- Storage classes (we only have one volume -> accept and ignore)
- Bucket subresource config APIs (GetObjectAttributes etc.)
- POST form uploads (browser multipart/form-data uploads)
- SigV2 (unless too many old clients are relevant)
- TLS (expect to run behind Caddy or similar)


Future Ideas
------------

- Object tagging
    - Need to find out how commonly this is used
    - This is almost free, but deferred because it's mostly used with mechanisms we excluded from the scope
- Versioning based on git (opt-in per bucket? .git/ with magic marker inside?)
    - Needs thought about mechanisms for history changes:
        - Deleting arbitrary versions (possible manually with interactive rebase)
        - Expiring old versions (possible manually with rebase)
    - Needs thought about how to implement support for cloning over http
- Crash safety


Stack
-----

- go 1.26
- stdlib router might need custom path handling (do not use dependency if we can do it trivially)
- sqlite (modernc.org/sqlite) for metadata
    - stored in .threecchi/ subdirectory
    - metadata reconciled with filesystem at startup (but don't pre-compute md5; discard/demote metadata that can't be generated from the file like multipart ETag)
    - at runtime, treat metadata as stale when mtime/size mismatch occurs
- container image (use podman)


Testing
-------

- test suite should encompass multiple clients that are commonly used, in order of priority:
    1. aws sdk for go (used in integration tests)
    2. aws cli (first client to use in container based tests)
    3. opentofu (specifically for state file locking)
    4. rclone (independent S3 implementation)
    5. python with boto3 (users will look for it)
- self-contained integration tests for every feature (use aws sdk for go)
- client tests should run in a container on a shared network with the service
    - use fixed bucket names with matching network aliases (no wildcard DNS)


Phases
------

Each phase must build, run in the container, and be verifiable end to end.
Sub-phases are PR sized slices of their phase that pass tests.

Version 0.1.0 Hina:
1. Skeleton: go module, HTTP server that answers every request with a proper
   S3 XML error, Containerfile, podman run instructions in README
2. Read-only, path-style, anonymous (Authorization accepted but ignored):
   ListBuckets, ListObjects v1+v2 (prefix/delimiter/pagination), GetObject
   with Range support, HeadBucket/HeadObject, path traversal rejection.
   Conditional GET/HEAD for the last modified cases (no ETags yet).
   Folders in buckets, and the free APIs mentioned above.
   This is the curl MVP.
   2a. Routing skeleton + GetObject/HeadObject with path-traversal rejection
   2b. Listing: ListBuckets, ListObjects v1+v2 with prefix/delimiter/pagination
   2c. Range and conditional GET (Last-Modified based), HeadBucket
   2d. Remaining free APIs
3. Writes via curl: PutObject (plain payloads only), DeleteObject,
   DeleteObjects (batch), CreateBucket/DeleteBucket, CopyObject.
   Atomic writes via temp file + rename.
   Conditional writes, in particular If-Match and If-None-Match (for locking);
   make sure ETag based ones return correct errors while we don't have ETag
   implemented yet.
   3a. PutObject+DeleteObject with atomic temp-file-rename, including conditional writes
   3b. Bucket create/delete
   3c. CopyObject
   3d. batch DeleteObjects
   3e. Directory-marker keys
4. Metadata: sqlite in .threecchi/, startup reconcile (prune orphans, no
   hashing), lazy ETag computation with mtime/size staleness rule,
   Content-Type and x-amz-meta-* storage.
   ETag based conditional requests and ETag retrofitting into existing If-Match etc.
   4a. sqlite introduction into codebase, startup reconcile + staleness rule
   4b. ETag computation and caching
   4c. Conditional requests upgraded to ETag
   4d. Content-Type and x-amz-meta-* storage
5. Multipart uploads (state lives in sqlite; multipart ETag format) 

Version 0.3.0 Katachi:
6. Auth and config CLI: SigV4 header verification, API keys with scopes
   managed via CLI and stored in the database, presigned query-string
   variant (with expiry enforcement), flag to keep anonymous mode for development.
   Region becomes a stored config value (default us-east-1, replaces the
   bucketRegion constant). Important: verify signatures using the region
   from the client's credential scope, never enforce ours — otherwise any
   client configured for a different region fails with baffling signature
   mismatches. The configured region only affects what we report
   (HeadBucket, GetBucketLocation).
   6a. config CLI + API key storage in sqlite
   6b. SigV4 header verification and scope enforcement, anonymous mode flag
       (read API key fresh from database for each request)
   6c. presigned query-string variant with expiry enforcement
   For regex scope enforcement: We enforce regular expressions anchored at
   both ends. For example the expressions "photos/", "/photos/", "^/photos/",
   and "^/photos/$" should give the same results. In other words, we
   normalize regular expressions.
7. Wire-format hardening: aws-chunked decoding, streaming SigV4 payloads,
   unsigned-payload-with-trailer, checksum trailers. This unlocks real
   clients.
   7a. aws-chunked decoding with unsigned payloads and trailer parsing
   7b. streaming-signed payload verification (STREAMING-AWS4-HMAC-SHA256-PAYLOAD)
   7c. checksum trailer validation (Content-MD5, CRC32 etc.)
8. Client test harness and virtual hosted style URLs: podman network,
   client containers, network aliases, host name configuration.
   8a. aws cli works and passes
   8b. opentofu also works and passes
   8c. rclone works and passes
   8d. boto3 work and passes
   
   Convention for client failures on unimplemented subresources: our 501s
   name the offending query parameter. If a target client probes a config
   subresource (?policy, ?cors, ?website, ?tagging, ?lifecycle,
   ?encryption), prefer the truthful S3 "absence" response over 501 — the
   specific error code (NoSuchBucketPolicy, NoSuchTagSet, ...) or an empty
   config XML — since client code paths treat "no config" as fine but may
   treat 501 as fatal. Five lines each, implement on demand only.

   Client compatibility notes:
   - Verify that quoting with &#34; vs &quot; is ok

   Convenience notes:
   - Configuration changes require a server restart; there should be a way to
     make it refresh from disk after a configuration change in the database
   - Listing all buckets: We don't support owners, therefore listing all buckets
     is all-or-nothing. Look into options (filtering by read acl, etc.)

When we start working on "not really necessary, but cool" features (see Future Ideas)
-------------------------------------------------------------------------------------

Version 0.9.0 Makoto no Ryuu:
TBD
