package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
)

// aws-chunked is a content encoding (not HTTP chunked transfer) that frames
// the payload as length-prefixed chunks with optional trailing headers:
//
//	<hex-size>[;ext]\r\n<data>\r\n ... 0\r\n<trailers>\r\n
//
// Here we decode the unsigned variant. Chunk-signature extensions on the
// size line are ignored (verifying them is the streaming-signed payload's
// job), and trailers are captured but not validated.

// payloadReader returns the object payload, transparently decoding
// aws-chunked uploads. Streaming signed payloads are not handled yet and
// draw a clear 501 instead of being misread as object content.
func (s *server) payloadReader(w http.ResponseWriter, r *http.Request) (io.Reader, bool) {
	switch r.Header.Get("X-Amz-Content-Sha256") {
	case "STREAMING-UNSIGNED-PAYLOAD-TRAILER", "STREAMING-UNSIGNED-PAYLOAD":
		return newChunkedReader(r.Body), true
	case "STREAMING-AWS4-HMAC-SHA256-PAYLOAD", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER":
		s.error(w, r, http.StatusNotImplemented, "NotImplemented", "streaming signed payloads are not supported yet")
		return nil, false
	default:
		return r.Body, true
	}
}

type chunkedReader struct {
	br       *bufio.Reader
	remain   int64 // bytes left in the current chunk
	done     bool
	err      error
	trailers http.Header
}

func newChunkedReader(r io.Reader) *chunkedReader {
	return &chunkedReader{br: bufio.NewReader(r)}
}

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.remain == 0 {
		if err := c.nextChunk(); err != nil {
			c.err = err
			return 0, err
		}
		if c.done {
			c.err = io.EOF
			return 0, io.EOF
		}
	}
	n := int64(len(p))
	if n > c.remain {
		n = c.remain
	}
	m, err := c.br.Read(p[:n])
	c.remain -= int64(m)
	switch {
	case err == nil && c.remain == 0:
		err = expectCRLF(c.br) // consume the \r\n after the chunk data
	case err == io.EOF && c.remain > 0:
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		c.err = err
	}
	return m, err
}

// Trailers returns the parsed trailing headers, available after the stream
// has been read to EOF.
func (c *chunkedReader) Trailers() http.Header { return c.trailers }

// nextChunk reads a size line and, at the terminating zero chunk, the trailers.
func (c *chunkedReader) nextChunk() error {
	line, err := readLine(c.br)
	if err != nil {
		return err
	}
	size := line
	if i := strings.IndexByte(size, ';'); i >= 0 { // drop chunk extensions
		size = size[:i]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(size), 16, 64)
	if err != nil || n < 0 {
		return fmt.Errorf("invalid aws-chunked size %q", line)
	}
	if n == 0 {
		c.trailers, err = readTrailers(c.br)
		c.done = true
		return err
	}
	c.remain = n
	return nil
}

// readLine returns one CRLF-terminated line without the terminator.
func readLine(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// expectCRLF consumes the two bytes that terminate a chunk's data.
func expectCRLF(br *bufio.Reader) error {
	var b [2]byte
	if _, err := io.ReadFull(br, b[:]); err != nil {
		return err
	}
	if b[0] != '\r' || b[1] != '\n' {
		return fmt.Errorf("aws-chunked: missing CRLF after chunk")
	}
	return nil
}

// readTrailers consumes trailing header lines up to the blank line.
func readTrailers(br *bufio.Reader) (http.Header, error) {
	h := http.Header{}
	for {
		line, err := readLine(br)
		if err == io.EOF {
			return h, nil // tolerate a missing final blank line
		}
		if err != nil {
			return h, err
		}
		if line == "" {
			return h, nil
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return h, fmt.Errorf("aws-chunked: malformed trailer %q", line)
		}
		h.Set(textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(k)), strings.TrimSpace(v))
	}
}
