package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"rmcsv/internal/library"
	"rmcsv/internal/vault"
)

func readerAddress(owner *vault.Owner, override string) (string, error) {
	if override == "" {
		override = owner.ReaderSite
	}
	reader, err := library.ReaderSite(override, owner.URL)
	if err != nil {
		return "", err
	}
	return reader.String(), nil
}

// In panel mode stdout is a private pipe to the tablet UI. The invitation is
// intentionally shown only on a user's request and expires after five minutes.
func linkBrowser(ctx context.Context, owner *vault.Owner, site string, panel bool) error {
	if site == "" {
		site = owner.ReaderSite
	}
	emit := func(event, value string) error {
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"event": event, "value": value})
	}
	present := func(link string) error {
		if panel {
			return emit("invite", link)
		}
		_, err := fmt.Fprintln(os.Stdout, "Open this private link in the browser you want to approve (valid for five minutes):\n"+link)
		return err
	}
	approve := func(ctx context.Context, code string) (bool, error) {
		if panel {
			if err := emit("confirm", code); err != nil {
				return false, err
			}
		} else {
			if _, err := fmt.Fprintf(os.Stdout, "Browser code %s %s. Press Enter only if the browser shows the same code, or enter cancel: ", code[:4], code[4:]); err != nil {
				return false, err
			}
		}
		done := make(chan bool, 1)
		go func() {
			line, err := bufio.NewReaderSize(os.Stdin, 128).ReadSlice('\n')
			if err != nil {
				done <- false
				return
			}
			reply := strings.TrimSpace(string(line))
			if panel {
				done <- reply == "approve "+code
			} else {
				done <- reply == ""
			}
		}()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case ok := <-done:
			return ok, nil
		}
	}
	if err := library.LinkBrowser(ctx, owner, site, present, approve); err != nil {
		return err
	}
	if panel {
		return emit("done", "")
	}
	fmt.Println("Browser approved. Return to your reader website on future visits.")
	return nil
}
