package server

import (
	"io"
	"net/http"

	"codeberg.org/snokatt/threecchi/internal/awschunked"
)

// payloadReader returns the object payload, transparently decoding
// aws-chunked uploads. Streaming signed payloads without a verified seed
// signature draw a clear error instead of being misread as object content.
func (s *server) payloadReader(w http.ResponseWriter, r *http.Request) (io.Reader, bool) {
	switch r.Header.Get("X-Amz-Content-Sha256") {
	case "STREAMING-UNSIGNED-PAYLOAD-TRAILER", "STREAMING-UNSIGNED-PAYLOAD":
		return awschunked.NewChunkedReader(r.Body), true
	case "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER":
		if cv := chunkVerifierFrom(r); cv != nil {
			return awschunked.NewSignedChunkedReader(r.Body, cv), true
		}
		if s.anonymous {
			// no key to verify against; the framing is the unsigned form
			// once the chunk-signature extensions are ignored
			return awschunked.NewChunkedReader(r.Body), true
		}
		s.error(w, r, http.StatusBadRequest, "AuthorizationHeaderMalformed",
			"streaming signed payload without a verified seed signature")
		return nil, false
	default:
		return r.Body, true
	}
}

// chunkVerifierKey carries a seeded chunk verifier from authentication to the
// payload reader through the request context.
type chunkVerifierKey struct{}

func chunkVerifierFrom(r *http.Request) *awschunked.ChunkVerifier {
	cv, _ := r.Context().Value(chunkVerifierKey{}).(*awschunked.ChunkVerifier)
	return cv
}
