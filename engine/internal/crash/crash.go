package crash

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	PhaseBefore = "before"
	PhaseAfter  = "after"
)

// Spec identifies a single deterministic crash boundary around an external effect.
type Spec struct {
	Effect  string `json:"effect"`
	OrderID string `json:"order_id"`
	When    string `json:"when"`
}

// Validate checks that the crash specification names a valid effect, order, and phase.
func (s Spec) Validate() error {
	if s.Effect != "shipment" && s.Effect != "receipt_email" {
		return fmt.Errorf("crash effect must be \"shipment\" or \"receipt_email\", got %q", s.Effect)
	}
	if strings.TrimSpace(s.OrderID) == "" {
		return errors.New("crash order_id is required")
	}
	if s.When != PhaseBefore && s.When != PhaseAfter {
		return fmt.Errorf("crash phase must be \"before\" or \"after\", got %q", s.When)
	}
	return nil
}

// Controller terminates and restarts the service under test.
type Controller interface {
	Kill(ctx context.Context) error
	Start(ctx context.Context) error
}

// ComposeController manages a Docker Compose service using SIGKILL and start.
type ComposeController struct {
	Service     string
	ComposeFile string
	Project     string
	// RunCommand executes a command with explicit arguments (no shell). Nil uses exec.CommandContext.
	RunCommand func(ctx context.Context, name string, args ...string) error
}

// Kill sends SIGKILL to the configured Docker Compose service and waits until it stops running.
func (c *ComposeController) Kill(ctx context.Context) error {
	args, err := c.baseArgs()
	if err != nil {
		return err
	}
	killArgs := append(append([]string(nil), args...), "kill", "-s", "SIGKILL", c.Service)
	if err := c.exec(ctx, "docker", killArgs...); err != nil {
		return fmt.Errorf("docker compose kill %q: %w", c.Service, err)
	}
	if c.RunCommand == nil {
		if err := c.waitStopped(ctx, args); err != nil {
			return fmt.Errorf("wait for %q to stop after SIGKILL: %w", c.Service, err)
		}
	}
	return nil
}

func (c *ComposeController) waitStopped(ctx context.Context, baseArgs []string) error {
	psArgs := append(append([]string(nil), baseArgs...), "ps", "--status", "running", "-q", c.Service)
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, err := exec.CommandContext(ctx, "docker", psArgs...).Output()
		if err != nil {
			return fmt.Errorf("docker compose ps: %w", err)
		}
		if strings.TrimSpace(string(out)) == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("service %q still running after 5s", c.Service)
		}
		t := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Start starts the previously killed Docker Compose service.
func (c *ComposeController) Start(ctx context.Context) error {
	args, err := c.baseArgs()
	if err != nil {
		return err
	}
	args = append(args, "start", c.Service)
	if err := c.exec(ctx, "docker", args...); err != nil {
		return fmt.Errorf("docker compose start %q: %w", c.Service, err)
	}
	return nil
}

func (c *ComposeController) baseArgs() ([]string, error) {
	if c == nil || strings.TrimSpace(c.Service) == "" {
		return nil, errors.New("compose crash service is required")
	}
	args := []string{"compose"}
	if strings.TrimSpace(c.ComposeFile) != "" {
		args = append(args, "-f", c.ComposeFile)
	}
	if strings.TrimSpace(c.Project) != "" {
		args = append(args, "-p", c.Project)
	}
	return args, nil
}

func (c *ComposeController) exec(ctx context.Context, name string, args ...string) error {
	if c.RunCommand != nil {
		return c.RunCommand(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}
