package region

import "testing"

func TestValidate(t *testing.T) {
	for _, ok := range []string{"us-east-1", "ap-southeast-3", "us-gov-west-1", "cn-north-1", "eu-central-2"} {
		if err := Validate(ok); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "US-EAST-1", "evil.com/#", "us-east-1.evil.com", "us east 1"} {
		if err := Validate(bad); err == nil {
			t.Errorf("Validate(%q) = nil, want an error", bad)
		}
	}
}
