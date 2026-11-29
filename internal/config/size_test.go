package config

import (
	"encoding/json"
	"testing"
)

func TestSizeUnmarshal(t *testing.T) {
	cases := map[string]struct {
		in   string
		want Size
	}{
		"number":       {`1048576`, 1 << 20},
		"numeric text": {`"1048576"`, 1 << 20},
		"upper kb":     {`"512KB"`, 512 << 10},
		"lower mb":     {`"2mb"`, 2 << 20},
		"mixed gb":     {`"1 Gb"`, 1 << 30},
		"bare b":       {`"42B"`, 42},
		"lower b":      {`"42b"`, 42},
		"tb":           {`"1TB"`, 1 << 40},
		"null":         {`null`, 0},
	}
	for name, tc := range cases {
		var s Size
		if err := json.Unmarshal([]byte(tc.in), &s); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if s != tc.want {
			t.Errorf("%s: got %d, want %d", name, s, tc.want)
		}
	}
}

func TestSizeUnmarshalErrors(t *testing.T) {
	for _, in := range []string{`"2XB"`, `"1.5MB"`, `"-1MB"`, `""`, `"abc"`, `true`, `{}`} {
		var s Size
		if err := json.Unmarshal([]byte(in), &s); err == nil {
			t.Errorf("%s: expected an error, got %d", in, s)
		}
	}
}

func TestLoadServerSizes(t *testing.T) {
	path := writeConfig(t, `{"listen":"tcp://127.0.0.1:1","psk":"x","settings":{
		"max_output_bytes":"1mb","max_transfer_bytes":"2 GB"}}`)
	s, err := LoadServer(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Settings.MaxOutputBytes != 1<<20 || s.Settings.MaxTransferBytes != 2<<30 {
		t.Fatalf("sizes = %d/%d", s.Settings.MaxOutputBytes, s.Settings.MaxTransferBytes)
	}
}
