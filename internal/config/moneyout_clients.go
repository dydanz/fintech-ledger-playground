package config

import (
	"errors"
	"fmt"
	"strings"
)

// MoneyOutClient is one caller of money-out-middleware's ops API: its id and
// the hex SHA-256 of its bearer token. The API is read-only, so a client has
// no grants beyond being known.
type MoneyOutClient struct {
	ID        string
	TokenHash string
}

// ParseMoneyOutClients parses MOM_CLIENTS: "id:sha256hex;id2:sha256hex". It
// rejects malformed ids and hashes, and duplicate ids or hashes. The error
// never contains a hash value.
func ParseMoneyOutClients(v string) ([]MoneyOutClient, error) {
	return parseClientList("MOM_CLIENTS", v)
}

// ParsePayoutClients parses PAYOUT_CLIENTS, the callers of payout-adapter's
// API, in the same form.
func ParsePayoutClients(v string) ([]MoneyOutClient, error) {
	return parseClientList("PAYOUT_CLIENTS", v)
}

func parseClientList(name, v string) ([]MoneyOutClient, error) {
	var out []MoneyOutClient
	ids, hashes := map[string]bool{}, map[string]bool{}
	for i, entry := range strings.Split(v, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("%s entry %d: want id:sha256hex", name, i+1)
		}
		c := MoneyOutClient{ID: strings.TrimSpace(parts[0]), TokenHash: strings.ToLower(strings.TrimSpace(parts[1]))}
		switch {
		case !clientIDPattern.MatchString(c.ID):
			return nil, fmt.Errorf("%s entry %d: client id must match %s", name, i+1, clientIDPattern)
		case !sha256Pattern.MatchString(c.TokenHash):
			return nil, fmt.Errorf("%s entry %d (%s): token hash must be 64 hex characters", name, i+1, c.ID)
		case ids[c.ID]:
			return nil, fmt.Errorf("%s: duplicate client id %s", name, c.ID)
		case hashes[c.TokenHash]:
			return nil, fmt.Errorf("%s entry %d (%s): token hash already used by another client", name, i+1, c.ID)
		}
		ids[c.ID], hashes[c.TokenHash] = true, true
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New(name + " is required")
	}
	return out, nil
}
