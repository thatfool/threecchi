package checksum

import (
	"encoding/binary"
	"testing"
)

// TestCRC64NVME pins the implementation to the standard check value: the
// CRC-64/NVME of "123456789" is 0xae8b14860a799888.
func TestCRC64NVME(t *testing.T) {
	h := checksumAlgos["crc64nvme"]()
	h.Write([]byte("123456789"))
	got := binary.BigEndian.Uint64(h.Sum(nil))
	if got != 0xae8b14860a799888 {
		t.Errorf("CRC64NVME check = %#016x, want 0xae8b14860a799888", got)
	}
}
