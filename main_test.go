package main

import (
	"reflect"
	"testing"
)

func TestUnknownConfigKeys(t *testing.T) {
	for _, tc := range []struct {
		json string
		want []string
	}{
		{`{"path": "/music", "FriendlyName": "x", "noTranscode": true}`, nil},
		{`{"snapcastStreams": ["snapcast-tcp://{host}:1704/{stream}"]}`, nil},
		{`{"snapcastStream": "snapcast-tcp://{host}:1704/{stream}", "path": "/music", "frendlyName": "x"}`,
			[]string{"frendlyName", "snapcastStream"}},
		// json:"-": not read from the file.
		{`{"AllowedIpNets": []}`, []string{"AllowedIpNets"}},
		// Not an object: the decoding error is reported elsewhere.
		{`[1, 2]`, nil},
	} {
		if got := unknownConfigKeys([]byte(tc.json)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("unknownConfigKeys(%s) = %q, want %q", tc.json, got, tc.want)
		}
	}
}
