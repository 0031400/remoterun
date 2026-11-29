package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Size is a byte count. In JSON it accepts either a number of bytes or a
// string with a unit, e.g. "512KB", "2mb" or "1 GB".
type Size int64

// Int returns the size as an int.
func (s Size) Int() int { return int(s) }

// Int64 returns the size in bytes.
func (s Size) Int64() int64 { return int64(s) }

const maxSize = Size(1<<63 - 1)

var sizeUnits = []struct {
	suffix string
	scale  int64
}{
	{"TB", 1 << 40},
	{"GB", 1 << 30},
	{"MB", 1 << 20},
	{"KB", 1 << 10},
	{"B", 1},
}

func (s *Size) UnmarshalJSON(b []byte) error {
	raw := strings.TrimSpace(string(b))
	if raw == "null" {
		*s = 0
		return nil
	}
	if strings.HasPrefix(raw, `"`) {
		var text string
		if err := json.Unmarshal(b, &text); err != nil {
			return err
		}
		n, err := parseSize(text)
		if err != nil {
			return err
		}
		*s = n
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return errors.New(`size must be a byte count or a string such as "2MB"`)
	}
	*s = Size(n)
	return nil
}

func parseSize(text string) (Size, error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return 0, errors.New("size must not be empty")
	}
	upper := strings.ToUpper(s)
	scale := int64(1)
	for _, u := range sizeUnits {
		if strings.HasSuffix(upper, u.suffix) {
			scale = u.scale
			upper = strings.TrimSpace(strings.TrimSuffix(upper, u.suffix))
			break
		}
	}
	n, err := strconv.ParseInt(upper, 10, 64)
	if err != nil {
		return 0, fmt.Errorf(`invalid size %q (use bytes or a string such as "512KB" or "2MB")`, text)
	}
	if n < 0 {
		return 0, fmt.Errorf("invalid size %q: must not be negative", text)
	}
	if n > int64(maxSize)/scale {
		return 0, fmt.Errorf("invalid size %q: too large", text)
	}
	return Size(n * scale), nil
}
