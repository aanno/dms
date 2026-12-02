package main

import "testing"

func TestSnapcastPortsComeFromTheTemplate(t *testing.T) {
	for _, c := range []struct {
		streams       []string
		port, control uint16
	}{
		{[]string{"snapcast-tcp://{host}:1704/{stream}?control=1705"}, 1704, 1705},
		{[]string{"snapcast-tcp://{host}:2704/{stream}"}, 2704, 2705},
		{[]string{"snapcast-ws://{host}:1780/{stream}", "snapcast-tcp://{host}:3000/{stream}?control=4000"}, 3000, 4000},
		{nil, 1704, 1705},
	} {
		if p, ctl := snapcastPorts(c.streams); p != c.port || ctl != c.control {
			t.Errorf("%v: %d %d", c.streams, p, ctl)
		}
	}
}
