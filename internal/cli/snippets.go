package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"posse/internal/snippets"
)

func printSnippets(e *env, items []snippets.Item) {
	if len(items) == 0 {
		fmt.Fprintln(e.out, "no snippets")
		return
	}
	tw := e.table()
	fmt.Fprintln(tw, "ID\tPINNED\tTITLE\tTEXT")
	for _, it := range items {
		pin := ""
		if it.Pinned {
			pin = "yes"
		}
		firstLine, _, _ := strings.Cut(strings.TrimSpace(it.Text), "\n")
		if len([]rune(firstLine)) > 64 {
			firstLine = string([]rune(firstLine)[:64]) + "…"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", it.ID, pin, dash(it.Title), firstLine)
	}
	_ = tw.Flush()
}

func cmdSnippetsList(e *env, args []string) error {
	fs := flag.NewFlagSet("snippets list", flag.ContinueOnError)
	locale := fs.String("locale", "", "locale for default starter snippets (e.g. zh-Hans, en)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("usage: posse snippets list [--locale L]")
	}
	var res snippets.ListResult
	return e.do("snippets.list", map[string]any{"locale": strings.TrimSpace(*locale)}, &res, func() {
		if res.Corrupt && res.LoadErr != "" {
			fmt.Fprintf(e.errOut, "warning: %s\n", res.LoadErr)
		}
		printSnippets(e, res.Items)
	})
}

func cmdSnippetsSave(e *env, args []string) error {
	fs := flag.NewFlagSet("snippets save", flag.ContinueOnError)
	id := fs.String("id", "", "existing snippet ID to update (omit to create)")
	title := fs.String("title", "", "snippet title")
	text := fs.String("text", "", "snippet body text")
	textFile := fs.String("text-file", "", "read snippet body from file (or - for stdin)")
	pinned := fs.Bool("pinned", false, "pin snippet to top")
	locale := fs.String("locale", "", "locale for starter fallback")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *text != "" && *textFile != "" {
		return fmt.Errorf("--text and --text-file cannot be used together")
	}
	body := *text
	if *textFile != "" {
		var b []byte
		if *textFile == "-" {
			b, err = io.ReadAll(io.LimitReader(os.Stdin, 256<<10))
		} else {
			b, err = os.ReadFile(*textFile)
		}
		if err != nil {
			return err
		}
		body = string(b)
	}
	if body == "" && len(pos) > 0 {
		body = strings.Join(pos, " ")
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("snippet text is required: pass --text, --text-file, or positional text")
	}
	var res snippets.MutateResult
	return e.do("snippets.save", map[string]any{
		"id":     strings.TrimSpace(*id),
		"title":  strings.TrimSpace(*title),
		"text":   body,
		"pinned": *pinned,
		"locale": strings.TrimSpace(*locale),
	}, &res, func() {
		if res.Item != nil {
			fmt.Fprintf(e.out, "saved snippet %s (%s)\n", res.Item.ID, dash(res.Item.Title))
			return
		}
		fmt.Fprintf(e.out, "saved snippets (rev=%d, total=%d)\n", res.Rev, len(res.Items))
	})
}

func cmdSnippetsRm(e *env, args []string) error {
	fs := flag.NewFlagSet("snippets rm", flag.ContinueOnError)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "snippets rm"); err != nil {
		return err
	}
	var res snippets.MutateResult
	return e.do("snippets.delete", map[string]any{"id": pos[0]}, &res, func() {
		fmt.Fprintf(e.out, "removed snippet %s (%d remaining)\n", pos[0], len(res.Items))
	})
}

func cmdSnippetsReorder(e *env, args []string) error {
	fs := flag.NewFlagSet("snippets reorder", flag.ContinueOnError)
	pinnedCSV := fs.String("pinned", "", "comma-separated snippet IDs to pin (empty resets none if flag passed)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "snippets reorder"); err != nil {
		return err
	}
	params := map[string]any{"ids": pos}
	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })
	if visited["pinned"] {
		var pinnedIDs []string
		for _, part := range strings.Split(*pinnedCSV, ",") {
			if p := strings.TrimSpace(part); p != "" {
				pinnedIDs = append(pinnedIDs, p)
			}
		}
		if pinnedIDs == nil {
			pinnedIDs = []string{}
		}
		params["pinnedIds"] = pinnedIDs
	}
	var res snippets.MutateResult
	return e.do("snippets.reorder", params, &res, func() {
		fmt.Fprintf(e.out, "reordered %d snippet(s) (rev=%d)\n", len(res.Items), res.Rev)
	})
}
