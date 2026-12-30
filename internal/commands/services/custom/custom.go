// Package custom implements commands for Custom Dev deployments.
package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/QDivZero/qdivzero-cli/internal/commands"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// New returns the custom service command tree.
func New(deps *commands.Deps) *cobra.Command {
	var forceReload bool
	dev := &cobra.Command{
		Use:   "dev <deployment-id> [file]",
		Short: "Sync a local file with a running Custom Dev deployment",
		Long: "Watch a Custom Dev deployment's app.py from a local file (default: app.py).\n" +
			"Get a Dev token from the console and enter it at the prompt or set QDIV0_DEV_TOKEN.\n" +
			"An existing local file is uploaded if it differs from the active source.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			deployment, err := uuid.Parse(args[0])
			if err != nil {
				return errors.New("custom dev: deployment ID must be a UUID")
			}
			if forceReload && len(args) == 2 {
				return errors.New("custom dev: --force-reload uses the active remote source; omit the local file")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			token, err := readDevToken(ctx, deps.Stdin, deps.Stderr)
			if err != nil {
				return fmt.Errorf("custom dev: %w", err)
			}
			path := "app.py"
			if len(args) == 2 {
				path = args[1]
			}
			jsonMode, _ := cmd.Flags().GetBool("json")
			out := devOutput{stdout: deps.Stdout, stderr: deps.Stderr, json: jsonMode}
			api := newDevAPI(deps.BaseURL, deployment.String(), token)

			if forceReload {
				err = api.forceReload(ctx, out)
			} else {
				err = api.watch(ctx, path, out)
			}
			if errors.Is(err, context.Canceled) {
				if forceReload {
					return fmt.Errorf("custom dev: setup was not confirmed; the reload may still be running: %w", err)
				}
				return out.emit("stopped", "Stopped watching; the deployment stays running.", "")
			}
			if err != nil {
				return fmt.Errorf("custom dev: %w", err)
			}
			return nil
		},
	}
	dev.Flags().BoolVar(&forceReload, "force-reload", false, "rerun setup on the active remote source")
	root := &cobra.Command{Use: "custom", Short: "Work with Custom Dev deployments"}
	root.AddCommand(dev)
	return root
}

func readDevToken(ctx context.Context, input io.Reader, diagnostics io.Writer) (string, error) {
	if token := strings.TrimSpace(os.Getenv("QDIV0_DEV_TOKEN")); token != "" {
		return token, nil
	}
	terminal, ok := input.(*os.File)
	if !ok || !term.IsTerminal(int(terminal.Fd())) {
		return "", errors.New("set QDIV0_DEV_TOKEN for non-interactive use")
	}
	raw, err := promptDevToken(ctx, terminal, diagnostics)
	if err != nil {
		return "", fmt.Errorf("read Dev token: %w", err)
	}
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", errors.New("Dev token is required")
	}
	return token, nil
}

func promptDevToken(ctx context.Context, input *os.File, diagnostics io.Writer) (token string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	fd := int(input.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, term.Restore(fd, state))
		if err != nil {
			fmt.Fprintln(diagnostics)
		}
	}()

	// Own the terminal mode outside the read so an interrupt can restore it
	// even while the read is blocked waiting for console input.
	console := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{input, diagnostics}, "")
	type result struct {
		value string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := console.ReadPassword("QDivZero Dev token: ")
		done <- result{value, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case answer := <-done:
		if errors.Is(answer.err, term.ErrPasteIndicator) {
			return answer.value, nil
		}
		if errors.Is(answer.err, io.EOF) {
			return "", errors.New("Dev token entry canceled")
		}
		return answer.value, answer.err
	}
}

type devOutput struct {
	stdout io.Writer
	stderr io.Writer
	json   bool
}

func (out devOutput) emit(event, message, operationID string) error {
	if out.json {
		return json.NewEncoder(out.stdout).Encode(struct {
			Event       string `json:"event"`
			Message     string `json:"message"`
			OperationID string `json:"operation_id,omitempty"`
		}{event, message, operationID})
	}
	if operationID != "" {
		message += " (operation " + operationID + ")"
	}
	_, err := fmt.Fprintln(out.stdout, message)
	return err
}
