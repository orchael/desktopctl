package awsx

import "testing"

func TestAMIHibernationVerified(t *testing.T) {
	for _, tc := range []struct {
		name string
		info *AMIInfo
		want bool
	}{
		{name: "missing image"},
		{name: "untagged", info: &AMIInfo{}},
		{name: "unverified", info: &AMIInfo{Tags: map[string]string{"HibernationVerified": "false"}}},
		{name: "exact verified tag", info: &AMIInfo{Tags: map[string]string{"HibernationVerified": "true"}}, want: true},
		{name: "recipient shared tag", info: &AMIInfo{Tags: map[string]string{"ec2:SharedTag/HibernationVerified": "true"}}, want: true},
		{name: "shared tag takes precedence", info: &AMIInfo{Tags: map[string]string{"HibernationVerified": "true", "ec2:SharedTag/HibernationVerified": "false"}}},
		{name: "ambiguous value", info: &AMIInfo{Tags: map[string]string{"HibernationVerified": "TRUE"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AMIHibernationVerified(tc.info); got != tc.want {
				t.Fatalf("AMIHibernationVerified() = %v, want %v", got, tc.want)
			}
		})
	}
}
