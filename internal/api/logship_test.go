package api

import "testing"

func TestShipperName(t *testing.T) {
	for in, want := range map[string]string{
		"node2":           "vector-node2",
		"Boatyard Node_2": "vector-boatyard-node-2",
		"---":             "vector-server",
	} {
		if got := shipperName(in); got != want {
			t.Errorf("shipperName(%q) = %q, want %q", in, got, want)
		}
	}
}
