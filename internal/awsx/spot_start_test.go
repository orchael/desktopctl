package awsx

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
)

type spotRequestSequence struct {
	statuses []string
	calls    int
}

func (s *spotRequestSequence) DescribeSpotInstanceRequests(_ context.Context, in *ec2.DescribeSpotInstanceRequestsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSpotInstanceRequestsOutput, error) {
	if len(in.SpotInstanceRequestIds) != 1 || in.SpotInstanceRequestIds[0] != "sir-test" {
		return nil, errors.New("unexpected Spot request ID")
	}
	index := s.calls
	if index >= len(s.statuses) {
		index = len(s.statuses) - 1
	}
	s.calls++
	return &ec2.DescribeSpotInstanceRequestsOutput{SpotInstanceRequests: []ec2types.SpotInstanceRequest{{
		Status: &ec2types.SpotInstanceStatus{Code: aws.String(s.statuses[index])},
	}}}, nil
}

func TestWaitSpotRequestStopComplete(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []string
		ready    bool
		calls    int
	}{
		{"transition", []string{"marked-for-stop", "instance-stopped-by-user"}, true, 2},
		{"already stopped", []string{"instance-stopped-by-user"}, true, 1},
		{"unrelated state", []string{"instance-stopped-no-capacity"}, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &spotRequestSequence{statuses: tc.statuses}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			ready, err := waitSpotRequestStopComplete(ctx, client, "sir-test", time.Millisecond)
			if err != nil || ready != tc.ready || client.calls != tc.calls {
				t.Fatalf("ready=%v calls=%d err=%v, want ready=%v calls=%d", ready, client.calls, err, tc.ready, tc.calls)
			}
		})
	}
}

func TestIncorrectSpotRequestState(t *testing.T) {
	if !isIncorrectSpotRequestState(&smithy.GenericAPIError{Code: "IncorrectSpotRequestState"}) {
		t.Fatal("expected transient Spot request error to be recognized")
	}
	if isIncorrectSpotRequestState(&smithy.GenericAPIError{Code: "InsufficientInstanceCapacity"}) {
		t.Fatal("capacity errors must not be retried as a Spot stop transition")
	}
}
