package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ChangelogCategoryFeature      = "feature"
	ChangelogCategoryImprovement  = "improvement"
	ChangelogCategoryFix          = "fix"
	ChangelogCategoryAnnouncement = "announcement"

	ChangelogStatusDraft     = "draft"
	ChangelogStatusPublished = "published"
	ChangelogStatusArchived  = "archived"

	MaxChangelogSlugRunes    = 80
	MaxChangelogVersionRunes = 32
	MaxChangelogTitleRunes   = 100
	MaxChangelogSummaryRunes = 500
	MaxChangelogBodyRunes    = 4000
)

var (
	// ErrChangelogInvalidInput indicates a validation error in changelog fields.
	ErrChangelogInvalidInput = errors.New("invalid changelog input")
	// ErrChangelogSlugConflict indicates another changelog entry already uses the requested slug.
	ErrChangelogSlugConflict = errors.New("changelog slug already exists")
	// ErrChangelogPublishedDelete prevents hard-deleting a currently published changelog entry.
	ErrChangelogPublishedDelete = errors.New("cannot delete a published changelog entry; archive it first")

	changelogSlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// ChangelogEntry represents one release note / changelog item stored in voicett.db.
type ChangelogEntry struct {
	ID           int64
	Slug         string
	Version      string
	Category     string
	Status       string
	NotifyOnJoin bool
	PublishSeq   int64
	TitleJA      string
	SummaryJA    string
	BodyJA       string
	TitleEN      string
	SummaryEN    string
	BodyEN       string
	PublishedAt  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// ChangelogCounts reports draft, published, archived, and total entry counts.
type ChangelogCounts struct {
	Draft     int `json:"draft"`
	Published int `json:"published"`
	Archived  int `json:"archived"`
	Total     int `json:"total"`
}

// ChangelogUpsertInput carries fields for creating a changelog entry.
type ChangelogUpsertInput struct {
	Slug         string
	Version      string
	Category     string
	Status       string
	NotifyOnJoin *bool
	TitleJA      string
	SummaryJA    string
	BodyJA       string
	TitleEN      string
	SummaryEN    string
	BodyEN       string
}

// ChangelogSlugUpsertInput carries fields for idempotent slug upsert (PUT).
// On create, nil optional fields use standard defaults; on update, nil optional fields
// preserve the existing entry's values while explicit empty strings clear them.
type ChangelogSlugUpsertInput struct {
	Version      *string
	Category     *string
	Status       *string
	NotifyOnJoin *bool
	TitleJA      string
	SummaryJA    string
	BodyJA       *string
	TitleEN      *string
	SummaryEN    *string
	BodyEN       *string
}

// ChangelogPatchInput carries optional fields for partial updates to an existing entry.
type ChangelogPatchInput struct {
	Slug         *string
	Version      *string
	Category     *string
	Status       *string
	NotifyOnJoin *bool
	TitleJA      *string
	SummaryJA    *string
	BodyJA       *string
	TitleEN      *string
	SummaryEN    *string
	BodyEN       *string
}

// NormalizeChangelogSlug validates and normalizes a changelog slug to lowercase ASCII kebab-case.
func NormalizeChangelogSlug(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || utf8.RuneCountInString(s) > MaxChangelogSlugRunes {
		return "", false
	}
	if !changelogSlugPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

// NormalizeChangelogCategory validates a changelog category.
func NormalizeChangelogCategory(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ChangelogCategoryFeature:
		return ChangelogCategoryFeature, true
	case ChangelogCategoryImprovement:
		return ChangelogCategoryImprovement, true
	case ChangelogCategoryFix:
		return ChangelogCategoryFix, true
	case ChangelogCategoryAnnouncement:
		return ChangelogCategoryAnnouncement, true
	default:
		return "", false
	}
}

// NormalizeChangelogStatus validates a changelog lifecycle status.
func NormalizeChangelogStatus(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ChangelogStatusDraft:
		return ChangelogStatusDraft, true
	case ChangelogStatusPublished:
		return ChangelogStatusPublished, true
	case ChangelogStatusArchived:
		return ChangelogStatusArchived, true
	default:
		return "", false
	}
}

func sanitizeSingleLineText(raw string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, raw)
	return strings.TrimSpace(cleaned)
}

func sanitizeMultilineText(raw string) string {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, normalized)
	return strings.TrimSpace(cleaned)
}

func validateChangelogFields(ent *ChangelogEntry) error {
	slug, ok := NormalizeChangelogSlug(ent.Slug)
	if !ok {
		return fmt.Errorf("%w: slug must be 1..%d lowercase alphanumeric/hyphen characters", ErrChangelogInvalidInput, MaxChangelogSlugRunes)
	}
	ent.Slug = slug

	ent.Version = sanitizeSingleLineText(ent.Version)
	if utf8.RuneCountInString(ent.Version) > MaxChangelogVersionRunes {
		return fmt.Errorf("%w: version exceeds %d characters", ErrChangelogInvalidInput, MaxChangelogVersionRunes)
	}

	cat, ok := NormalizeChangelogCategory(ent.Category)
	if !ok {
		return fmt.Errorf("%w: invalid category %q", ErrChangelogInvalidInput, ent.Category)
	}
	ent.Category = cat

	st, ok := NormalizeChangelogStatus(ent.Status)
	if !ok {
		return fmt.Errorf("%w: invalid status %q", ErrChangelogInvalidInput, ent.Status)
	}
	ent.Status = st

	ent.TitleJA = sanitizeSingleLineText(ent.TitleJA)
	if ent.TitleJA == "" || utf8.RuneCountInString(ent.TitleJA) > MaxChangelogTitleRunes {
		return fmt.Errorf("%w: title_ja is required and must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogTitleRunes)
	}
	ent.SummaryJA = sanitizeMultilineText(ent.SummaryJA)
	if ent.SummaryJA == "" || utf8.RuneCountInString(ent.SummaryJA) > MaxChangelogSummaryRunes {
		return fmt.Errorf("%w: summary_ja is required and must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogSummaryRunes)
	}
	ent.BodyJA = sanitizeMultilineText(ent.BodyJA)
	if utf8.RuneCountInString(ent.BodyJA) > MaxChangelogBodyRunes {
		return fmt.Errorf("%w: body_ja must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogBodyRunes)
	}

	ent.TitleEN = sanitizeSingleLineText(ent.TitleEN)
	if utf8.RuneCountInString(ent.TitleEN) > MaxChangelogTitleRunes {
		return fmt.Errorf("%w: title_en must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogTitleRunes)
	}
	ent.SummaryEN = sanitizeMultilineText(ent.SummaryEN)
	if utf8.RuneCountInString(ent.SummaryEN) > MaxChangelogSummaryRunes {
		return fmt.Errorf("%w: summary_en must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogSummaryRunes)
	}
	ent.BodyEN = sanitizeMultilineText(ent.BodyEN)
	if utf8.RuneCountInString(ent.BodyEN) > MaxChangelogBodyRunes {
		return fmt.Errorf("%w: body_en must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogBodyRunes)
	}
	return nil
}

const changelogSelectCols = `id, slug, version, category, status, notify_on_join, publish_seq,
	title_ja, summary_ja, body_ja, title_en, summary_en, body_en,
	published_at, created_at, updated_at`

func scanChangelogRow(scanner interface{ Scan(dest ...any) error }) (ChangelogEntry, error) {
	var (
		ent          ChangelogEntry
		notifyInt    int
		publishedSec sql.NullInt64
		createdSec   int64
		updatedSec   int64
	)
	if err := scanner.Scan(
		&ent.ID,
		&ent.Slug,
		&ent.Version,
		&ent.Category,
		&ent.Status,
		&notifyInt,
		&ent.PublishSeq,
		&ent.TitleJA,
		&ent.SummaryJA,
		&ent.BodyJA,
		&ent.TitleEN,
		&ent.SummaryEN,
		&ent.BodyEN,
		&publishedSec,
		&createdSec,
		&updatedSec,
	); err != nil {
		return ChangelogEntry{}, err
	}
	ent.NotifyOnJoin = notifyInt != 0
	if publishedSec.Valid {
		t := time.Unix(publishedSec.Int64, 0).UTC()
		ent.PublishedAt = &t
	}
	ent.CreatedAt = time.Unix(createdSec, 0).UTC()
	ent.UpdatedAt = time.Unix(updatedSec, 0).UTC()
	return ent, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}

func nextPublishSeqTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO changelog_meta (id, last_publish_seq) VALUES (1, 0);`); err != nil {
		return 0, fmt.Errorf("ensure changelog_meta row: %w", err)
	}
	var nextSeq int64
	if err := tx.QueryRowContext(ctx, `
		UPDATE changelog_meta
		SET last_publish_seq = MAX(last_publish_seq, (SELECT COALESCE(MAX(publish_seq), 0) FROM changelog_entries)) + 1
		WHERE id = 1
		RETURNING last_publish_seq;
	`).Scan(&nextSeq); err != nil {
		return 0, fmt.Errorf("advance publish_seq: %w", err)
	}
	return nextSeq, nil
}

// CountChangelog returns entry counts grouped by lifecycle status.
func (s *Store) CountChangelog(ctx context.Context) (ChangelogCounts, error) {
	rows, err := s.MainReader().QueryContext(ctx, `SELECT status, COUNT(*) FROM changelog_entries GROUP BY status;`)
	if err != nil {
		return ChangelogCounts{}, fmt.Errorf("count changelog: %w", err)
	}
	defer rows.Close()

	var counts ChangelogCounts
	for rows.Next() {
		var status string
		var cnt int
		if err := rows.Scan(&status, &cnt); err != nil {
			return ChangelogCounts{}, fmt.Errorf("scan changelog count: %w", err)
		}
		switch status {
		case ChangelogStatusDraft:
			counts.Draft = cnt
		case ChangelogStatusPublished:
			counts.Published = cnt
		case ChangelogStatusArchived:
			counts.Archived = cnt
		}
		counts.Total += cnt
	}
	return counts, rows.Err()
}

// ListChangelog returns changelog entries ordered newest-first optionally filtered by status.
func (s *Store) ListChangelog(ctx context.Context, statusFilter string, limit int) ([]ChangelogEntry, ChangelogCounts, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}

	counts, err := s.CountChangelog(ctx)
	if err != nil {
		return nil, ChangelogCounts{}, err
	}

	filter := strings.ToLower(strings.TrimSpace(statusFilter))
	var rows *sql.Rows
	if filter == ChangelogStatusDraft || filter == ChangelogStatusPublished || filter == ChangelogStatusArchived {
		rows, err = s.MainReader().QueryContext(ctx, `
			SELECT `+changelogSelectCols+`
			FROM changelog_entries
			WHERE status = ?
			ORDER BY publish_seq DESC, updated_at DESC, id DESC
			LIMIT ?;
		`, filter, limit)
	} else {
		rows, err = s.MainReader().QueryContext(ctx, `
			SELECT `+changelogSelectCols+`
			FROM changelog_entries
			ORDER BY CASE WHEN status = 'draft' THEN 0 WHEN status = 'published' THEN 1 ELSE 2 END ASC,
			         publish_seq DESC, updated_at DESC, id DESC
			LIMIT ?;
		`, limit)
	}
	if err != nil {
		return nil, ChangelogCounts{}, fmt.Errorf("list changelog: %w", err)
	}
	defer rows.Close()

	items := make([]ChangelogEntry, 0)
	for rows.Next() {
		ent, scanErr := scanChangelogRow(rows)
		if scanErr != nil {
			return nil, ChangelogCounts{}, fmt.Errorf("scan changelog row: %w", scanErr)
		}
		items = append(items, ent)
	}
	if err := rows.Err(); err != nil {
		return nil, ChangelogCounts{}, err
	}
	return items, counts, nil
}

// ListPublishedChangelog returns published changelog entries ordered by publish_seq DESC, id DESC.
func (s *Store) ListPublishedChangelog(ctx context.Context, limit int) ([]ChangelogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.MainReader().QueryContext(ctx, `
		SELECT `+changelogSelectCols+`
		FROM changelog_entries
		WHERE status = 'published'
		ORDER BY publish_seq DESC, id DESC
		LIMIT ?;
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list published changelog: %w", err)
	}
	defer rows.Close()

	items := make([]ChangelogEntry, 0)
	for rows.Next() {
		ent, scanErr := scanChangelogRow(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan published changelog row: %w", scanErr)
		}
		items = append(items, ent)
	}
	return items, rows.Err()
}

// GetChangelogByID fetches one changelog entry by ID, returning nil when not found.
func (s *Store) GetChangelogByID(ctx context.Context, id int64) (*ChangelogEntry, error) {
	row := s.MainReader().QueryRowContext(ctx, `SELECT `+changelogSelectCols+` FROM changelog_entries WHERE id = ?;`, id)
	ent, err := scanChangelogRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get changelog by id: %w", err)
	}
	return &ent, nil
}

// GetChangelogBySlug fetches one changelog entry by slug, returning nil when not found.
func (s *Store) GetChangelogBySlug(ctx context.Context, slug string) (*ChangelogEntry, error) {
	norm, ok := NormalizeChangelogSlug(slug)
	if !ok {
		return nil, nil
	}
	row := s.MainReader().QueryRowContext(ctx, `SELECT `+changelogSelectCols+` FROM changelog_entries WHERE slug = ?;`, norm)
	ent, err := scanChangelogRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get changelog by slug: %w", err)
	}
	return &ent, nil
}

func buildEntryFromUpsert(input ChangelogUpsertInput) ChangelogEntry {
	cat := strings.TrimSpace(input.Category)
	if cat == "" {
		cat = ChangelogCategoryFeature
	}
	st := strings.TrimSpace(input.Status)
	if st == "" {
		st = ChangelogStatusDraft
	}
	notify := true
	if input.NotifyOnJoin != nil {
		notify = *input.NotifyOnJoin
	}
	return ChangelogEntry{
		Slug:         input.Slug,
		Version:      input.Version,
		Category:     cat,
		Status:       st,
		NotifyOnJoin: notify,
		TitleJA:      input.TitleJA,
		SummaryJA:    input.SummaryJA,
		BodyJA:       input.BodyJA,
		TitleEN:      input.TitleEN,
		SummaryEN:    input.SummaryEN,
		BodyEN:       input.BodyEN,
	}
}

// CreateChangelog inserts a new changelog entry. When status is "published", a monotonic
// publish_seq and published_at timestamp are assigned atomically.
func (s *Store) CreateChangelog(ctx context.Context, input ChangelogUpsertInput, now time.Time) (ChangelogEntry, error) {
	ent := buildEntryFromUpsert(input)
	if err := validateChangelogFields(&ent); err != nil {
		return ChangelogEntry{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	var created ChangelogEntry
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		var (
			publishSeq   int64
			publishedArg any
		)
		if ent.Status == ChangelogStatusPublished {
			seq, seqErr := nextPublishSeqTx(ctx, tx)
			if seqErr != nil {
				return seqErr
			}
			publishSeq = seq
			publishedArg = nowUnix
		}
		row := tx.QueryRowContext(ctx, `
			INSERT INTO changelog_entries (
				slug, version, category, status, notify_on_join, publish_seq,
				title_ja, summary_ja, body_ja, title_en, summary_en, body_en,
				published_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			RETURNING `+changelogSelectCols+`;
		`,
			ent.Slug, ent.Version, ent.Category, ent.Status, boolToInt(ent.NotifyOnJoin), publishSeq,
			ent.TitleJA, ent.SummaryJA, ent.BodyJA, ent.TitleEN, ent.SummaryEN, ent.BodyEN,
			publishedArg, nowUnix, nowUnix,
		)
		scanned, scanErr := scanChangelogRow(row)
		if scanErr != nil {
			if isUniqueConstraintErr(scanErr) {
				return ErrChangelogSlugConflict
			}
			return fmt.Errorf("insert changelog: %w", scanErr)
		}
		created = scanned
		return nil
	})
	if err != nil {
		return ChangelogEntry{}, err
	}
	return created, nil
}

// UpsertChangelogBySlug creates or updates a changelog entry keyed by slug (idempotent for MCP).
// Returns (entry, created, err). Existing publish_seq / published_at and omitted optional fields
// are preserved across updates; explicit empty strings clear optional text fields.
func (s *Store) UpsertChangelogBySlug(ctx context.Context, slug string, input ChangelogSlugUpsertInput, now time.Time) (ChangelogEntry, bool, error) {
	normSlug, ok := NormalizeChangelogSlug(slug)
	if !ok {
		return ChangelogEntry{}, false, fmt.Errorf("%w: slug must be 1..%d lowercase alphanumeric/hyphen characters", ErrChangelogInvalidInput, MaxChangelogSlugRunes)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	var (
		result  ChangelogEntry
		created bool
	)
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+changelogSelectCols+` FROM changelog_entries WHERE slug = ?;`, normSlug)
		existing, findErr := scanChangelogRow(row)
		if errors.Is(findErr, sql.ErrNoRows) {
			createIn := ChangelogUpsertInput{
				Slug:         normSlug,
				NotifyOnJoin: input.NotifyOnJoin,
				TitleJA:      input.TitleJA,
				SummaryJA:    input.SummaryJA,
			}
			if input.Version != nil {
				createIn.Version = *input.Version
			}
			if input.Category != nil {
				createIn.Category = *input.Category
			}
			if input.Status != nil {
				createIn.Status = *input.Status
			}
			if input.BodyJA != nil {
				createIn.BodyJA = *input.BodyJA
			}
			if input.TitleEN != nil {
				createIn.TitleEN = *input.TitleEN
			}
			if input.SummaryEN != nil {
				createIn.SummaryEN = *input.SummaryEN
			}
			if input.BodyEN != nil {
				createIn.BodyEN = *input.BodyEN
			}
			ent := buildEntryFromUpsert(createIn)
			if err := validateChangelogFields(&ent); err != nil {
				return err
			}

			var (
				publishSeq   int64
				publishedArg any
			)
			if ent.Status == ChangelogStatusPublished {
				seq, seqErr := nextPublishSeqTx(ctx, tx)
				if seqErr != nil {
					return seqErr
				}
				publishSeq = seq
				publishedArg = nowUnix
			}
			insRow := tx.QueryRowContext(ctx, `
				INSERT INTO changelog_entries (
					slug, version, category, status, notify_on_join, publish_seq,
					title_ja, summary_ja, body_ja, title_en, summary_en, body_en,
					published_at, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				RETURNING `+changelogSelectCols+`;
			`,
				ent.Slug, ent.Version, ent.Category, ent.Status, boolToInt(ent.NotifyOnJoin), publishSeq,
				ent.TitleJA, ent.SummaryJA, ent.BodyJA, ent.TitleEN, ent.SummaryEN, ent.BodyEN,
				publishedArg, nowUnix, nowUnix,
			)
			scanned, scanErr := scanChangelogRow(insRow)
			if scanErr != nil {
				return fmt.Errorf("upsert insert changelog: %w", scanErr)
			}
			result = scanned
			created = true
			return nil
		}
		if findErr != nil {
			return fmt.Errorf("upsert lookup changelog: %w", findErr)
		}

		// Preserve existing optional fields when nil; apply provided values otherwise.
		cur := existing
		cur.TitleJA = input.TitleJA
		cur.SummaryJA = input.SummaryJA
		if input.Version != nil {
			cur.Version = *input.Version
		}
		if input.Category != nil && strings.TrimSpace(*input.Category) != "" {
			cur.Category = *input.Category
		}
		if input.Status != nil && strings.TrimSpace(*input.Status) != "" {
			cur.Status = *input.Status
		}
		if input.NotifyOnJoin != nil {
			cur.NotifyOnJoin = *input.NotifyOnJoin
		}
		if input.BodyJA != nil {
			cur.BodyJA = *input.BodyJA
		}
		if input.TitleEN != nil {
			cur.TitleEN = *input.TitleEN
		}
		if input.SummaryEN != nil {
			cur.SummaryEN = *input.SummaryEN
		}
		if input.BodyEN != nil {
			cur.BodyEN = *input.BodyEN
		}
		if err := validateChangelogFields(&cur); err != nil {
			return err
		}

		publishSeq := cur.PublishSeq
		var publishedArg any
		if cur.PublishedAt != nil {
			publishedArg = cur.PublishedAt.Unix()
		}
		if cur.Status == ChangelogStatusPublished && publishSeq == 0 {
			seq, seqErr := nextPublishSeqTx(ctx, tx)
			if seqErr != nil {
				return seqErr
			}
			publishSeq = seq
			if publishedArg == nil {
				publishedArg = nowUnix
			}
		}

		updRow := tx.QueryRowContext(ctx, `
			UPDATE changelog_entries
			SET version = ?, category = ?, status = ?, notify_on_join = ?, publish_seq = ?,
			    title_ja = ?, summary_ja = ?, body_ja = ?, title_en = ?, summary_en = ?, body_en = ?,
			    published_at = ?, updated_at = ?
			WHERE id = ?
			RETURNING `+changelogSelectCols+`;
		`,
			cur.Version, cur.Category, cur.Status, boolToInt(cur.NotifyOnJoin), publishSeq,
			cur.TitleJA, cur.SummaryJA, cur.BodyJA, cur.TitleEN, cur.SummaryEN, cur.BodyEN,
			publishedArg, nowUnix, existing.ID,
		)
		scanned, scanErr := scanChangelogRow(updRow)
		if scanErr != nil {
			return fmt.Errorf("upsert update changelog: %w", scanErr)
		}
		result = scanned
		created = false
		return nil
	})
	if err != nil {
		return ChangelogEntry{}, false, err
	}
	return result, created, nil
}

func isChangelogPatchEmpty(patch ChangelogPatchInput) bool {
	return patch.Slug == nil &&
		patch.Version == nil &&
		patch.Category == nil &&
		patch.Status == nil &&
		patch.NotifyOnJoin == nil &&
		patch.TitleJA == nil &&
		patch.SummaryJA == nil &&
		patch.BodyJA == nil &&
		patch.TitleEN == nil &&
		patch.SummaryEN == nil &&
		patch.BodyEN == nil
}

// UpdateChangelog applies partial updates to an existing changelog entry by ID.
// Returns nil when no matching ID exists.
func (s *Store) UpdateChangelog(ctx context.Context, id int64, patch ChangelogPatchInput, now time.Time) (*ChangelogEntry, error) {
	if id <= 0 {
		return nil, nil
	}
	if isChangelogPatchEmpty(patch) {
		return nil, fmt.Errorf("%w: at least one field must be provided", ErrChangelogInvalidInput)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	var (
		updated ChangelogEntry
		found   bool
	)
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+changelogSelectCols+` FROM changelog_entries WHERE id = ?;`, id)
		cur, findErr := scanChangelogRow(row)
		if errors.Is(findErr, sql.ErrNoRows) {
			return nil
		}
		if findErr != nil {
			return fmt.Errorf("load changelog for update: %w", findErr)
		}

		if patch.Slug != nil {
			cur.Slug = *patch.Slug
		}
		if patch.Version != nil {
			cur.Version = *patch.Version
		}
		if patch.Category != nil {
			cur.Category = *patch.Category
		}
		if patch.Status != nil {
			cur.Status = *patch.Status
		}
		if patch.NotifyOnJoin != nil {
			cur.NotifyOnJoin = *patch.NotifyOnJoin
		}
		if patch.TitleJA != nil {
			cur.TitleJA = *patch.TitleJA
		}
		if patch.SummaryJA != nil {
			cur.SummaryJA = *patch.SummaryJA
		}
		if patch.BodyJA != nil {
			cur.BodyJA = *patch.BodyJA
		}
		if patch.TitleEN != nil {
			cur.TitleEN = *patch.TitleEN
		}
		if patch.SummaryEN != nil {
			cur.SummaryEN = *patch.SummaryEN
		}
		if patch.BodyEN != nil {
			cur.BodyEN = *patch.BodyEN
		}

		if err := validateChangelogFields(&cur); err != nil {
			return err
		}

		publishSeq := cur.PublishSeq
		var publishedArg any
		if cur.PublishedAt != nil {
			publishedArg = cur.PublishedAt.Unix()
		}
		if cur.Status == ChangelogStatusPublished && publishSeq == 0 {
			seq, seqErr := nextPublishSeqTx(ctx, tx)
			if seqErr != nil {
				return seqErr
			}
			publishSeq = seq
			if publishedArg == nil {
				publishedArg = nowUnix
			}
		}

		updRow := tx.QueryRowContext(ctx, `
			UPDATE changelog_entries
			SET slug = ?, version = ?, category = ?, status = ?, notify_on_join = ?, publish_seq = ?,
			    title_ja = ?, summary_ja = ?, body_ja = ?, title_en = ?, summary_en = ?, body_en = ?,
			    published_at = ?, updated_at = ?
			WHERE id = ?
			RETURNING `+changelogSelectCols+`;
		`,
			cur.Slug, cur.Version, cur.Category, cur.Status, boolToInt(cur.NotifyOnJoin), publishSeq,
			cur.TitleJA, cur.SummaryJA, cur.BodyJA, cur.TitleEN, cur.SummaryEN, cur.BodyEN,
			publishedArg, nowUnix, id,
		)
		scanned, scanErr := scanChangelogRow(updRow)
		if scanErr != nil {
			if isUniqueConstraintErr(scanErr) {
				return ErrChangelogSlugConflict
			}
			return fmt.Errorf("update changelog: %w", scanErr)
		}
		updated = scanned
		found = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &updated, nil
}

// DeleteChangelog permanently removes a draft or archived changelog entry.
// Returns ErrChangelogPublishedDelete if the entry is currently published.
func (s *Store) DeleteChangelog(ctx context.Context, id int64) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	var deleted bool
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM changelog_entries WHERE id = ?;`, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check changelog status for delete: %w", err)
		}
		if status == ChangelogStatusPublished {
			return ErrChangelogPublishedDelete
		}
		res, delErr := tx.ExecContext(ctx, `DELETE FROM changelog_entries WHERE id = ?;`, id)
		if delErr != nil {
			return fmt.Errorf("delete changelog: %w", delErr)
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// GetGuildChangelogSeen returns a guild's last seen publish_seq and whether a state row exists.
func (s *Store) GetGuildChangelogSeen(ctx context.Context, guildID string) (int64, bool, error) {
	var seq int64
	err := s.MainReader().QueryRowContext(ctx,
		`SELECT last_seen_publish_seq FROM guild_changelog_state WHERE guild_id = ?;`,
		guildID,
	).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get guild changelog state: %w", err)
	}
	return seq, true, nil
}

// UpsertGuildChangelogSeen monotonically advances a guild's last seen publish_seq.
func (s *Store) UpsertGuildChangelogSeen(ctx context.Context, guildID string, seq int64, now time.Time) error {
	if seq < 0 {
		seq = 0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO guild_changelog_state (guild_id, last_seen_publish_seq, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(guild_id) DO UPDATE SET
				last_seen_publish_seq = MAX(guild_changelog_state.last_seen_publish_seq, excluded.last_seen_publish_seq),
				updated_at = excluded.updated_at;
		`, guildID, seq, now.Unix())
		if err != nil {
			return fmt.Errorf("upsert guild changelog state: %w", err)
		}
		return nil
	})
}

// RollbackGuildChangelogSeen reverts a just-written cursor when /join voice open fails asynchronously.
// Only modifies the row if its current value still equals expectedSeq so concurrent newer updates win.
func (s *Store) RollbackGuildChangelogSeen(ctx context.Context, guildID string, expectedSeq int64, prevSeq int64, prevExisted bool, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	return withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		if !prevExisted {
			_, err := tx.ExecContext(ctx,
				`DELETE FROM guild_changelog_state WHERE guild_id = ? AND last_seen_publish_seq = ?;`,
				guildID, expectedSeq,
			)
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE guild_changelog_state SET last_seen_publish_seq = ?, updated_at = ?
			 WHERE guild_id = ? AND last_seen_publish_seq = ?;`,
			prevSeq, now.Unix(), guildID, expectedSeq,
		)
		return err
	})
}
