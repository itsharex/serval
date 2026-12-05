package zmodem

import (
	"context"
	"io"
	"testing"
)

func FuzzZmodemDetectorAndDecode(f *testing.F) {
	f.Add([]byte("rz\r**\x18B00000000000000\r\n"))
	f.Add([]byte("rz waiting to receive.**\x18B0100000023be50\r\n"))
	f.Add([]byte("\x18\x18\x18\x18\x18"))
	f.Add([]byte("**\x18A\x00\x00\x00\x00\x00\x00\x00"))
	f.Add([]byte("**\x18C\x01\x00\x00\x00\x00\x00\x00\x00\x00"))

	f.Fuzz(func(t *testing.T, data []byte) {
		var det Detector
		_, _, _ = det.Scan(data)
		det.Reset()
		if len(data) > 1 {
			mid := len(data) / 2
			_, _, _ = det.Scan(data[:mid])
			_, _, _ = det.Scan(data[mid:])
		}

		r := newReader(context.Background(), Stream{
			Recv: func(context.Context) ([]byte, error) { return nil, io.EOF },
		}, data)
		for range 4 {
			_, _, err := r.readHeader()
			if err != nil {
				break
			}
		}
	})
}
