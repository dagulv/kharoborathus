package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrIdentifierConflict = errors.New("conflicting entity identifier")

type IdentifierKey struct {
	Scheme, Namespace, Value string
}

// Identifier is supplied by a verified registry import, never by model extraction.
// Dates are calendar dates with an inclusive start and exclusive end.
type Identifier struct {
	Key                IdentifierKey
	Entity, Source     string
	Verified           bool
	ValidFrom, ValidTo *time.Time
}

var (
	leiFormat    = regexp.MustCompile(`^[A-Z0-9]{18}[0-9]{2}$`)
	orgFormat    = regexp.MustCompile(`^[0-9]{2}[2-9][0-9]{3}-?[0-9]{4}$`)
	qidFormat    = regexp.MustCompile(`^Q[1-9][0-9]*$`)
	isinFormat   = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{9}[0-9]$`)
	micFormat    = regexp.MustCompile(`^[A-Z0-9]{4}$`)
	tickerFormat = regexp.MustCompile(`^[A-Z0-9]+([.-][A-Z0-9]+)*$`)
)

// ISIN and LEI checksums expand A through Z to decimal 10 through 35.
func identifierDigits(value string) string {
	var digits strings.Builder
	for _, c := range value {
		if c >= 'A' {
			digits.WriteString(strconv.Itoa(int(c-'A') + 10))
		} else {
			digits.WriteRune(c)
		}
	}
	return digits.String()
}

func luhnValid(digits string) bool {
	sum := 0
	for n := range len(digits) {
		d := int(digits[len(digits)-1-n] - '0')
		if n%2 == 1 {
			d *= 2
		}
		sum += d/10 + d%10
	}
	return sum%10 == 0
}

func (k IdentifierKey) normalize() (IdentifierKey, error) {
	k.Scheme = strings.ToLower(strings.TrimSpace(k.Scheme))
	k.Namespace = strings.ToUpper(strings.TrimSpace(k.Namespace))
	k.Value = strings.ToUpper(strings.TrimSpace(k.Value))
	ok := false
	switch k.Scheme {
	case "lei":
		if k.Namespace == "" && leiFormat.MatchString(k.Value) {
			rem := 0
			for _, c := range identifierDigits(k.Value) {
				rem = (rem*10 + int(c-'0')) % 97
			}
			ok = rem == 1
		}
	case "orgnr":
		if k.Namespace == "SE" && orgFormat.MatchString(k.Value) {
			k.Value = strings.ReplaceAll(k.Value, "-", "")
			ok = luhnValid(k.Value)
		}
	case "qid":
		ok = k.Namespace == "" && qidFormat.MatchString(k.Value)
	case "isin":
		ok = k.Namespace == "" && isinFormat.MatchString(k.Value) && luhnValid(identifierDigits(k.Value))
	case "ticker":
		ok = micFormat.MatchString(k.Namespace) && tickerFormat.MatchString(k.Value)
	}
	if !ok {
		return IdentifierKey{}, fmt.Errorf("invalid identifier for scheme %q", k.Scheme)
	}
	return k, nil
}

func (k IdentifierKey) scope() string { return k.Scheme + "/" + k.Namespace + "/" + k.Value }

// Call after acquiring the complete sorted set of entity locks.
func lockIdentifiers(ctx context.Context, tx pgx.Tx, keys []IdentifierKey) error {
	scopes := make([]string, 0, len(keys))
	for _, k := range keys {
		scopes = append(scopes, k.scope())
	}
	slices.Sort(scopes)
	for _, scope := range slices.Compact(scopes) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('identifier/' || $1))`, scope); err != nil {
			return fmt.Errorf("lock identifier: %w", err)
		}
	}
	return nil
}

func PutIdentifier(ctx context.Context, tx pgx.Tx, i Identifier) error {
	k, err := i.Key.normalize()
	if err != nil {
		return err
	}
	source := strings.TrimSpace(i.Source)
	if !i.Verified || source == "" {
		return errors.New("identifier needs a verified source")
	}
	if i.ValidFrom != nil && i.ValidTo != nil && i.ValidFrom.Format(time.DateOnly) >= i.ValidTo.Format(time.DateOnly) {
		return errors.New("empty identifier interval")
	}
	if err := lockEntity(ctx, tx, i.Entity); err != nil {
		return err
	}
	var kind string
	if err := tx.QueryRow(ctx, `SELECT kind FROM entities WHERE key=$1 AND enabled FOR UPDATE`, i.Entity).Scan(&kind); err != nil {
		return fmt.Errorf("get identifier owner: %w", err)
	}
	if !identifierAllowed(kind, k.Scheme) {
		return ErrIdentifierConflict
	}
	if err := lockIdentifiers(ctx, tx, []IdentifierKey{k}); err != nil {
		return err
	}

	// Entity lock serializes changes to one legal identity. Scope lock
	// serializes competing assignments of the same value to different owners.
	var overlap, conflict bool
	err = tx.QueryRow(ctx, `
 SELECT count(*) > 0,
        coalesce(bool_or(entity<>$1 OR value<>$4 OR daterange(valid_from,valid_to) <> daterange($5::date,$6::date)),false)
 FROM entity_identifiers
 WHERE scheme=$2 AND namespace=$3
 AND (value=$4 OR (entity=$1 AND scheme IN ('lei','orgnr','qid')))
 AND daterange(valid_from,valid_to) && daterange($5,$6)`, i.Entity, k.Scheme, k.Namespace, k.Value, i.ValidFrom, i.ValidTo).Scan(&overlap, &conflict)
	if err != nil {
		return fmt.Errorf("check identifier overlap: %w", err)
	}
	if conflict {
		return ErrIdentifierConflict
	}
	if overlap {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO entity_identifiers(entity,scheme,namespace,value,valid_from,valid_to,source)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, i.Entity, k.Scheme, k.Namespace, k.Value, i.ValidFrom, i.ValidTo, source); err != nil {
		return fmt.Errorf("put identifier: %w", err)
	}
	return nil
}

func LookupIdentifier(ctx context.Context, tx pgx.Tx, key IdentifierKey, at time.Time) (string, error) {
	k, err := key.normalize()
	if err != nil {
		return "", err
	}
	var owner string
	if err := tx.QueryRow(ctx, `SELECT entity FROM entity_identifiers i JOIN entities e ON i.entity=e.key
 WHERE scheme=$1 AND namespace=$2 AND value=$3 AND daterange(valid_from,valid_to) @> $4::date
 AND e.enabled AND e.kind<>'person'`, k.Scheme, k.Namespace, k.Value, at).Scan(&owner); err != nil {
		return "", fmt.Errorf("lookup identifier: %w", err)
	}
	return owner, nil
}

func RetireIdentifier(ctx context.Context, tx pgx.Tx, owner string, key IdentifierKey, end time.Time) error {
	k, err := key.normalize()
	if err != nil {
		return err
	}
	if err := lockEntity(ctx, tx, owner); err != nil {
		return err
	}
	if err := lockIdentifiers(ctx, tx, []IdentifierKey{k}); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE entity_identifiers SET valid_to=$5
 WHERE entity=$1 AND scheme=$2 AND namespace=$3 AND value=$4
 AND (valid_from IS NULL OR valid_from<$5) AND (valid_to IS NULL OR valid_to>=$5)`, owner, k.Scheme, k.Namespace, k.Value, end)
	if err != nil {
		return fmt.Errorf("retire identifier: %w", err)
	}
	if result.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func identifierAllowed(kind, scheme string) bool {
	return kind == "company" || kind == "organization" || (scheme == "qid" && kind != "person")
}

func validateIdentifierKind(ctx context.Context, tx pgx.Tx, key, kind string) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT scheme FROM entity_identifiers WHERE entity=$1`, key)
	if err != nil {
		return fmt.Errorf("read identifier schemes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var scheme string
		if err := rows.Scan(&scheme); err != nil {
			return fmt.Errorf("scan identifier scheme: %w", err)
		}
		if !identifierAllowed(kind, scheme) {
			return ErrIdentifierConflict
		}
	}
	return rows.Err()
}

// Both entity locks must already be held through validation and transfer.
func validateIdentifierMerge(ctx context.Context, tx pgx.Tx, from, to, targetKind string) error {
	rows, err := tx.Query(ctx, `SELECT scheme,namespace,value FROM entity_identifiers WHERE entity IN ($1,$2)`, from, to)
	if err != nil {
		return fmt.Errorf("get merge identifiers: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[IdentifierKey])
	if err != nil {
		return fmt.Errorf("collect merge identifiers: %w", err)
	}
	for _, k := range keys {
		if !identifierAllowed(targetKind, k.Scheme) {
			return ErrIdentifierConflict
		}
	}
	if err := lockIdentifiers(ctx, tx, keys); err != nil {
		return err
	}
	var conflict bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT FROM entity_identifiers a JOIN entity_identifiers b USING(scheme,namespace)
 WHERE a.entity=$1 AND b.entity=$2 AND a.scheme IN ('lei','orgnr','qid')
 AND a.value<>b.value AND daterange(a.valid_from,a.valid_to) && daterange(b.valid_from,b.valid_to))`, from, to).Scan(&conflict)
	if err != nil {
		return fmt.Errorf("validate merge identifiers: %w", err)
	}
	if conflict {
		return ErrIdentifierConflict
	}
	return nil
}

func transferIdentifiers(ctx context.Context, tx pgx.Tx, from, to string) error {
	if _, err := tx.Exec(ctx, `UPDATE entity_identifiers SET entity=$2 WHERE entity=$1`, from, to); err != nil {
		return fmt.Errorf("transfer identifiers: %w", err)
	}
	return nil
}
