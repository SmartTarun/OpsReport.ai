package postgres

import "testing"

func TestRefuseMetadataAddresses(t *testing.T) {
	for addr, bad := range map[string]bool{
		"169.254.169.254:80": true, "[fe80::1]:5432": true, "0.0.0.0:5432": true, "[::]:5432": true, "[fd00:ec2::254]:80": true, "224.0.0.1:5432": true,
		"10.0.0.5:5432": false, "127.0.0.1:55432": false, "192.168.1.9:5432": false, "203.0.113.7:5432": false,
	} {
		if err := refuseAddr(addr); (err != nil) != bad {
			t.Errorf("%s: refused=%v, want %v (%v)", addr, err != nil, bad, err)
		}
	}
}
