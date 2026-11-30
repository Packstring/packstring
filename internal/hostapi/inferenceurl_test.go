package hostapi

import "testing"

func TestValidateInferenceURL(t *testing.T) {
	good := map[string]string{
		"http://192.168.50.40:8080/v1":    "http://192.168.50.40:8080/v1",
		"http://192.168.50.40:8080":       "http://192.168.50.40:8080/v1",
		"http://192.168.50.40:8080/":      "http://192.168.50.40:8080/v1",
		" https://192.168.0.5/v1/ ":   "https://192.168.0.5/v1",
		"http://172.16.0.1:1/v1":      "http://172.16.0.1:1/v1",
		"http://172.31.255.254:80":    "http://172.31.255.254:80/v1",
		"http://10.0.0.1:8080/api/v1": "http://10.0.0.1:8080/api/v1",
	}
	for in, want := range good {
		got, err := ValidateInferenceURL(in)
		if err != nil || got != want {
			t.Errorf("ValidateInferenceURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"",
		"192.168.50.40:8080",                // no scheme
		"ftp://192.168.50.40/v1",            // wrong scheme
		"http://8.8.8.8:8080/v1",        // public
		"http://1.1.1.1/v1",             // public
		"http://172.32.0.1:8080/v1",     // just outside 172.16/12
		"http://172.15.255.255:8080/v1", // just below 172.16/12
		"http://192.169.0.1/v1",         // outside 192.168/16
		"http://100.64.0.1/v1",          // CGNAT, not RFC 1918
		"http://127.0.0.1:8080/v1",      // loopback can't reach other machines
		"http://169.254.1.1/v1",         // link-local
		"http://0.0.0.0:8080/v1",        // unspecified
		"http://255.255.255.255/v1",     // broadcast
		"http://[::1]:8080/v1",          // IPv6 loopback
		"http://[fd00::1]:8080/v1",      // IPv6 ULA: IPv4 only
		"http://[::ffff:8.8.8.8]:80/v1",
		"http://[::ffff:192.168.50.40]:8080/v1", // mapped private: plain IPv4 only // mapped public
		"http://localhost:8080/v1",      // name
		"http://gpu-box.lan:8080/v1",    // name
		"http://user:pw@192.168.50.40/v1",   // credentials
		"http://192.168.50.40/v1?x=1",       // query
		"http://192.168.50.40:0/v1",         // port 0
		"http://192.168.50.40:99999/v1",     // bad port
	}
	for _, in := range bad {
		if got, err := ValidateInferenceURL(in); err == nil {
			t.Errorf("ValidateInferenceURL(%q) = %q, want an error", in, got)
		}
	}
}
