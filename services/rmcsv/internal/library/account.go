package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"rmcsv/internal/vault"
)

var (
	usernamePattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,62}[A-Za-z0-9]$`)
	ErrInvalidUsername     = errors.New("use 3–64 letters (A–Z), digits, dots, underscores or hyphens; start and end with a letter or digit")
	ErrUsernameUnavailable = errors.New("that username is unavailable; choose another one")
)

// BindWebsiteUsername only links a public account locator to the published vault.
// The setup command handles the encrypted password envelope in a separate step.
func BindWebsiteUsername(ctx context.Context, owner *vault.Owner, state, name string) error {
	name = strings.Trim(name, " ")
	if !usernamePattern.MatchString(name) {
		return ErrInvalidUsername
	}
	// Validate ASCII before folding so Unicode lookalikes cannot alias another name.
	name = strings.ToLower(name)
	if owner.Username != "" && owner.Username != name {
		return fmt.Errorf("this tablet already uses the website username %q", owner.Username)
	}
	if owner.Checkpoint == nil {
		return errors.New("publish the first backup before linking a website username")
	}
	if err := owner.Validate(); err != nil {
		return err
	}
	hash := digest([]byte("rmcsv/account/v1\x00" + name))
	body, err := json.Marshal(map[string]string{"account": hash})
	if err != nil {
		return err
	}
	_, status, err := request(ctx, &owner.Access, owner.WriteToken, http.MethodPut, "/account", body, 1024)
	if status == http.StatusConflict {
		return ErrUsernameUnavailable
	}
	if err != nil {
		return fmt.Errorf("saving website username: %w", err)
	}
	if status != http.StatusNoContent {
		return errors.New("the relay did not confirm the website username")
	}
	if owner.Username == name {
		return nil
	}
	updated := *owner
	updated.Username = name
	if err := vault.Save(state, &updated); err != nil {
		return fmt.Errorf("username registered; retry with %q to save the tablet profile: %w", name, err)
	}
	*owner = updated
	return nil
}
