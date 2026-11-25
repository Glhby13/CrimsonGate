// Author / Agent: Claude Code (claude-opus-5-5)
package go_ora

import (
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"testing"
)

func TestParseBFileLocatorNamesBounds(t *testing.T) {
	build := func(dir, file string) []byte {
		b := make([]byte, 16)
		b = binary.BigEndian.AppendUint16(b, uint16(len(dir)))
		b = append(b, dir...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(file)))
		return append(b, file...)
	}
	d, f, err := parseBFileLocatorNames(build("DATA_DIR", "x.csv"))
	if err != nil || string(d) != "DATA_DIR" || string(f) != "x.csv" {
		t.Fatalf("valid locator: dir=%q file=%q err=%v", d, f, err)
	}
	bad := map[string][]byte{
		"dirLen 65535":      append(binary.BigEndian.AppendUint16(make([]byte, 16), 0xFFFF), 0),
		"truncated dirLen":  make([]byte, 17),
		"truncated fileLen": append(binary.BigEndian.AppendUint16(make([]byte, 16), 1), 'D'),
		"fileLen too big":   append(append(binary.BigEndian.AppendUint16(make([]byte, 16), 1), 'D'), 0xFF, 0xFF, 'F'),
	}
	for name, loc := range bad {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s: panic %v", name, r)
				}
			}()
			_, _, err := parseBFileLocatorNames(loc)
			if !errors.Is(err, driver.ErrBadConn) {
				t.Fatalf("%s: want ErrBadConn, got %v", name, err)
			}
		}()
	}
}
