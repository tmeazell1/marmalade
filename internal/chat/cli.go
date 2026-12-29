package chat

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/tmeazell1/marmalade/internal/agent"
	"github.com/tmeazell1/marmalade/internal/tools"
)

type Session interface {
	AskWithTrace(context.Context, tools.Role, string) (string, []agent.ToolTrace, error)
	Reset(context.Context) error
}

func CLI(ctx context.Context, session Session, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 4097)
	if _, err := fmt.Fprintln(out, "Read-only chat. Commands: /clear, /quit"); err != nil {
		return err
	}
	for {
		if _, err := fmt.Fprint(out, "You: "); err != nil {
			return err
		}
		if !scanner.Scan() {
			return scanner.Err()
		}
		text := strings.TrimSpace(scanner.Text())
		switch text {
		case "":
			continue
		case "/quit", "/exit":
			return nil
		case "/clear":
			if err := session.Reset(ctx); err != nil {
				return err
			}
			if _, err := fmt.Fprintln(out, "Conversation cleared."); err != nil {
				return err
			}
			continue
		}
		answer, traces, err := session.AskWithTrace(ctx, tools.Admin, text)
		for _, trace := range traces {
			source := ""
			if trace.Source != "" {
				source = " (" + trace.Source + ")"
			}
			if _, writeErr := fmt.Fprintf(out, "  Tool: %s%s %s in %d ms\n", trace.Name, source, trace.Status, trace.DurationMS); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if answer != "" {
				if _, writeErr := fmt.Fprintf(out, "Marmalade: %s\n", answer); writeErr != nil {
					return writeErr
				}
			}
			if _, err := fmt.Fprintf(out, "Error: %s\n", err); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintf(out, "Marmalade: %s\n", answer); err != nil {
			return err
		}
	}
}
