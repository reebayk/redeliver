package crash

import (
	"context"
	"strings"
	"testing"
)

func TestSpecValidate(t *testing.T) {
	tests := []struct {
		name    string
		spec    Spec
		wantErr string
	}{
		{name: "valid before shipment", spec: Spec{Effect: "shipment", OrderID: "ord_1", When: PhaseBefore}},
		{name: "valid after receipt_email", spec: Spec{Effect: "receipt_email", OrderID: "ord_2", When: PhaseAfter}},
		{name: "invalid effect", spec: Spec{Effect: "sms", OrderID: "ord_1", When: PhaseBefore}, wantErr: "crash effect"},
		{name: "missing order_id", spec: Spec{Effect: "shipment", OrderID: "  ", When: PhaseBefore}, wantErr: "order_id"},
		{name: "invalid phase", spec: Spec{Effect: "shipment", OrderID: "ord_1", When: "during"}, wantErr: "crash phase"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.spec.Validate()
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestComposeControllerCommands(t *testing.T) {
	var calls []string
	ctrl := &ComposeController{
		Service:     "store",
		ComposeFile: "deploy/compose.test.yml",
		Project:     "redeliver-test",
		RunCommand: func(_ context.Context, name string, args ...string) error {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil
		},
	}

	if err := ctrl.Kill(context.Background()); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
	if err := ctrl.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	wantKill := "docker compose -f deploy/compose.test.yml -p redeliver-test kill -s SIGKILL store"
	wantStart := "docker compose -f deploy/compose.test.yml -p redeliver-test start store"
	if len(calls) != 2 || calls[0] != wantKill || calls[1] != wantStart {
		t.Fatalf("calls = %v, want [%q %q]", calls, wantKill, wantStart)
	}
}

func TestComposeControllerRequiresService(t *testing.T) {
	ctrl := &ComposeController{}
	if err := ctrl.Kill(context.Background()); err == nil {
		t.Fatal("expected error when service is empty")
	}
	if err := ctrl.Start(context.Background()); err == nil {
		t.Fatal("expected error when service is empty")
	}
}
