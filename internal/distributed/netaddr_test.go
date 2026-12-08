package distributed

import "testing"

func TestIsLoopbackAddr(t *testing.T) {
	for _, addr := range []string{
		"127.0.0.1:8090",
		"localhost:8090",
		"[::1]:8090",
		"[::1%lo]:8090",
	} {
		if !IsLoopbackAddr(addr) {
			t.Fatalf("%q should be loopback", addr)
		}
	}
	for _, addr := range []string{
		":8090",
		"0.0.0.0:8090",
		"[::]:8090",
		"example.com:8090",
		"192.168.1.10:8090",
		"not-an-address",
	} {
		if IsLoopbackAddr(addr) {
			t.Fatalf("%q should not be loopback", addr)
		}
	}
}
