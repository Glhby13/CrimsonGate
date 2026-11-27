package plugin

import (
	"testing"
	"time"

	goora "github.com/sijms/go-ora/v2"
)

func TestFrameDatetimeUsesDriverValues(t *testing.T) {
	want := time.Date(2025, 6, 1, 12, 34, 56, 123456789, time.FixedZone("offset", -7*3600))
	for _, typ := range []string{"DATE", "TIMESTAMP", "TIMESTAMP WITH TIME ZONE", "TIMESTAMP WITH LOCAL TIME ZONE", "TimeStampTZ_DTY"} {
		t.Run(typ, func(t *testing.T) {
			f := fieldFor("ts", typ, 0, 0, false)
			for _, v := range []any{want, goora.TimeStamp(want), goora.TimeStampTZ(want), nil} {
				if err := appendValue(f, v); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 3; i++ {
				got := f.At(i).(*time.Time)
				if got == nil || !got.Equal(want) || got.Nanosecond() != want.Nanosecond() || got.Format("-07:00") != "-07:00" {
					t.Fatalf("driver datetime changed: %v", got)
				}
			}
			if !f.NilAt(3) {
				t.Fatal("SQL NULL lost")
			}
			// Even ISO-looking strings must not be guessed: DATE/TIMESTAMP arrive as
			// driver time types, regardless of session NLS format, territory or language.
			for _, v := range []any{"01-JUN-25", "01.06.2025 12:34:56", "2025-06-01T12:34:56Z", []byte("01/06/2025")} {
				if err := appendValue(f, v); err == nil {
					t.Errorf("accepted NLS/string datetime %T", v)
				}
			}
			if f.Len() != 4 {
				t.Fatal("failed conversion appended a value")
			}
		})
	}
}
