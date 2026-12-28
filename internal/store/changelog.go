package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

	MaxChangelogVersionRunes = 32
	MaxChangelogTitleRunes   = 100
	MaxChangelogBodyRunes    = 12000
	MaxChangelogGitRefRunes  = 128
)

var (
	// ErrChangelogInvalidInput indicates a validation error in changelog fields.
	ErrChangelogInvalidInput = errors.New("invalid changelog input")
	// ErrChangelogSlugConflict indicates another changelog entry already uses the requested version/slug.
	ErrChangelogSlugConflict = errors.New("changelog version already exists")
	// ErrChangelogPublishedDelete prevents hard-deleting a currently published changelog entry.
	ErrChangelogPublishedDelete = errors.New("cannot delete a published changelog entry; archive it first")
	// ErrChangelogAlreadyPublished prevents automated draft upserts from overwriting an already published release.
	ErrChangelogAlreadyPublished = errors.New("changelog version is already published")
)

// ChangelogEntry represents one release note / changelog item stored in voicett.db.
// Slug and Version are always identical Pride Versioning identifiers (e.g. "v1.0.0").
type ChangelogEntry struct {
	ID                int64
	Slug              string
	Version           string
	Categories        []string
	Status            string
	NotifyOnJoin      bool
	PublishSeq        int64
	TitleJA           string
	BodyJA            string
	TitleEN           string
	BodyEN            string
	GitFromRef        string
	GitToSHA          string
	GitHubReleaseID   int64
	GitHubReleaseURL  string
	ReviewChannelID   string
	ReviewMessageID   string
	AnnounceChannelID string
	AnnounceMessageID string
	ExternalSyncedAt  *time.Time
	PublishedAt       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// PrimaryCategory returns the first category tag or "feature" as fallback.
func (e ChangelogEntry) PrimaryCategory() string {
	if len(e.Categories) > 0 && e.Categories[0] != "" {
		return e.Categories[0]
	}
	return ChangelogCategoryFeature
}

// LeadJA extracts the first plain-text lead paragraph from BodyJA.
func (e ChangelogEntry) LeadJA() string {
	return ExtractChangelogLeadParagraph(e.BodyJA)
}

// LeadEN extracts the first plain-text lead paragraph from BodyEN.
func (e ChangelogEntry) LeadEN() string {
	return ExtractChangelogLeadParagraph(e.BodyEN)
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
	Slug              string
	Version           string
	Categories        []string
	Status            string
	NotifyOnJoin      *bool
	TitleJA           string
	BodyJA            string
	TitleEN           string
	BodyEN            string
	GitFromRef        string
	GitToSHA          string
	GitHubReleaseID   int64
	GitHubReleaseURL  string
	ReviewChannelID   string
	ReviewMessageID   string
	AnnounceChannelID string
	AnnounceMessageID string
}

// ChangelogSlugUpsertInput carries fields for idempotent version/slug upsert (PUT).
// On create, nil optional fields use standard defaults; on update, nil optional fields
// preserve the existing entry's values while explicit empty strings clear them.
type ChangelogSlugUpsertInput struct {
	Categories        *[]string
	Status            *string
	NotifyOnJoin      *bool
	TitleJA           string
	BodyJA            string
	TitleEN           *string
	BodyEN            *string
	GitFromRef        *string
	GitToSHA          *string
	RejectIfPublished bool
}

// ChangelogPatchInput carries optional fields for partial updates to an existing entry.
type ChangelogPatchInput struct {
	Slug              *string
	Version           *string
	Categories        *[]string
	Status            *string
	NotifyOnJoin      *bool
	TitleJA           *string
	BodyJA            *string
	TitleEN           *string
	BodyEN            *string
	GitFromRef        *string
	GitToSHA          *string
	GitHubReleaseID   *int64
	GitHubReleaseURL  *string
	ReviewChannelID   *string
	ReviewMessageID   *string
	AnnounceChannelID *string
	AnnounceMessageID *string
	ExternalSyncedAt  *time.Time
	RequireStatus     string
}

// ChangelogSyncMetaPatch updates external synchronization metadata without modifying content fields.
type ChangelogSyncMetaPatch struct {
	GitFromRef        *string
	GitToSHA          *string
	GitHubReleaseID   *int64
	GitHubReleaseURL  *string
	ReviewChannelID   *string
	ReviewMessageID   *string
	AnnounceChannelID *string
	AnnounceMessageID *string
	ExternalSyncedAt  *time.Time
}

// NormalizeChangelogCategory validates a single changelog category.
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

func validateOptionalGitSHA(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", nil
	}
	if !gitSHAPattern.MatchString(v) {
		return "", fmt.Errorf("%w: git_to_sha must be a 7..40 character hex commit hash", ErrChangelogInvalidInput)
	}
	return v, nil
}

func validateOptionalHTTPSURL(raw, field string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%w: %s must be a valid https URL", ErrChangelogInvalidInput, field)
	}
	return u.String(), nil
}

func validateChangelogSnowflake(raw, field string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if !snowflakeDigitsPattern.MatchString(v) {
		return "", fmt.Errorf("%w: %s must be a valid Discord ID", ErrChangelogInvalidInput, field)
	}
	return v, nil
}

func resolveUnifiedVersion(version, slug string) (string, error) {
	vRaw := strings.TrimSpace(version)
	sRaw := strings.TrimSpace(slug)
	if vRaw == "" && sRaw == "" {
		return "", fmt.Errorf("%w: version is required (format vX.Y.Z)", ErrChangelogInvalidInput)
	}
	var (
		normV string
		normS string
		ok    bool
	)
	if vRaw != "" {
		normV, ok = NormalizeChangelogVersion(vRaw)
		if !ok {
			return "", fmt.Errorf("%w: version must follow Pride Versioning vX.Y.Z (e.g. v1.0.0)", ErrChangelogInvalidInput)
		}
	}
	if sRaw != "" {
		normS, ok = NormalizeChangelogVersion(sRaw)
		if !ok {
			return "", fmt.Errorf("%w: slug must match Pride Versioning vX.Y.Z (e.g. v1.0.0)", ErrChangelogInvalidInput)
		}
	}
	if normV != "" && normS != "" && normV != normS {
		return "", fmt.Errorf("%w: slug (%s) must match version (%s)", ErrChangelogInvalidInput, normS, normV)
	}
	if normV != "" {
		return normV, nil
	}
	return normS, nil
}

func validateChangelogFields(ent *ChangelogEntry) error {
	unified, err := resolveUnifiedVersion(ent.Version, ent.Slug)
	if err != nil {
		return err
	}
	ent.Slug = unified
	ent.Version = unified

	cats, ok := NormalizeChangelogCategories(ent.Categories)
	if !ok {
		return fmt.Errorf("%w: categories must contain 1..4 valid values (feature, improvement, fix, announcement)", ErrChangelogInvalidInput)
	}
	ent.Categories = cats

	st, ok := NormalizeChangelogStatus(ent.Status)
	if !ok {
		return fmt.Errorf("%w: invalid status %q", ErrChangelogInvalidInput, ent.Status)
	}
	ent.Status = st

	ent.TitleJA = sanitizeSingleLineText(ent.TitleJA)
	if ent.TitleJA == "" || utf8.RuneCountInString(ent.TitleJA) > MaxChangelogTitleRunes {
		return fmt.Errorf("%w: title_ja is required and must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogTitleRunes)
	}
	ent.BodyJA = sanitizeMultilineText(ent.BodyJA)
	if ent.BodyJA == "" || utf8.RuneCountInString(ent.BodyJA) > MaxChangelogBodyRunes {
		return fmt.Errorf("%w: body_ja is required and must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogBodyRunes)
	}

	ent.TitleEN = sanitizeSingleLineText(ent.TitleEN)
	if utf8.RuneCountInString(ent.TitleEN) > MaxChangelogTitleRunes {
		return fmt.Errorf("%w: title_en must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogTitleRunes)
	}
	ent.BodyEN = sanitizeMultilineText(ent.BodyEN)
	if utf8.RuneCountInString(ent.BodyEN) > MaxChangelogBodyRunes {
		return fmt.Errorf("%w: body_en must be at most %d characters", ErrChangelogInvalidInput, MaxChangelogBodyRunes)
	}

	ent.GitFromRef = sanitizeSingleLineText(ent.GitFromRef)
	if utf8.RuneCountInString(ent.GitFromRef) > MaxChangelogGitRefRunes {
		return fmt.Errorf("%w: git_from_ref exceeds %d characters", ErrChangelogInvalidInput, MaxChangelogGitRefRunes)
	}
	if ent.GitToSHA, err = validateOptionalGitSHA(ent.GitToSHA); err != nil {
		return err
	}
	if ent.GitHubReleaseID < 0 {
		return fmt.Errorf("%w: github_release_id must be non-negative", ErrChangelogInvalidInput)
	}
	if ent.GitHubReleaseURL, err = validateOptionalHTTPSURL(ent.GitHubReleaseURL, "github_release_url"); err != nil {
		return err
	}
	if ent.ReviewChannelID, err = validateChangelogSnowflake(ent.ReviewChannelID, "review_channel_id"); err != nil {
		return err
	}
	if ent.ReviewMessageID, err = validateChangelogSnowflake(ent.ReviewMessageID, "review_message_id"); err != nil {
		return err
	}
	if ent.AnnounceChannelID, err = validateChangelogSnowflake(ent.AnnounceChannelID, "announce_channel_id"); err != nil {
		return err
	}
	if ent.AnnounceMessageID, err = validateChangelogSnowflake(ent.AnnounceMessageID, "announce_message_id"); err != nil {
		return err
	}
	return nil
}

func encodeCategoriesJSON(cats []string) string {
	raw, err := json.Marshal(cats)
	if err != nil {
		return `["feature"]`
	}
	return string(raw)
}

func decodeCategoriesJSON(rawJSON, fallbackCategory string) []string {
	var parsed []string
	if strings.TrimSpace(rawJSON) != "" {
		if err := json.Unmarshal([]byte(rawJSON), &parsed); err == nil {
			if norm, ok := NormalizeChangelogCategories(parsed); ok {
				return norm
			}
		}
	}
	if norm, ok := NormalizeChangelogCategory(fallbackCategory); ok {
		return []string{norm}
	}
	return []string{ChangelogCategoryFeature}
}

const changelogSelectCols = `id, slug, version, category, categories_json, status, notify_on_join, publish_seq,
	title_ja, body_ja, title_en, body_en,
	git_from_ref, git_to_sha, github_release_id, github_release_url,
	review_channel_id, review_message_id, announce_channel_id, announce_message_id,
	external_synced_at, published_at, created_at, updated_at`

func scanChangelogRow(scanner interface{ Scan(dest ...any) error }) (ChangelogEntry, error) {
	var (
		ent            ChangelogEntry
		fallbackCat    string
		categoriesJSON string
		notifyInt      int
		externalSec    sql.NullInt64
		publishedSec   sql.NullInt64
		createdSec     int64
		updatedSec     int64
	)
	if err := scanner.Scan(
		&ent.ID,
		&ent.Slug,
		&ent.Version,
		&fallbackCat,
		&categoriesJSON,
		&ent.Status,
		&notifyInt,
		&ent.PublishSeq,
		&ent.TitleJA,
		&ent.BodyJA,
		&ent.TitleEN,
		&ent.BodyEN,
		&ent.GitFromRef,
		&ent.GitToSHA,
		&ent.GitHubReleaseID,
		&ent.GitHubReleaseURL,
		&ent.ReviewChannelID,
		&ent.ReviewMessageID,
		&ent.AnnounceChannelID,
		&ent.AnnounceMessageID,
		&externalSec,
		&publishedSec,
		&createdSec,
		&updatedSec,
	); err != nil {
		return ChangelogEntry{}, err
	}
	ent.Categories = decodeCategoriesJSON(categoriesJSON, fallbackCat)
	if ent.Version == "" {
		ent.Version = ent.Slug
	}
	ent.NotifyOnJoin = notifyInt != 0
	if externalSec.Valid {
		t := time.Unix(externalSec.Int64, 0).UTC()
		ent.ExternalSyncedAt = &t
	}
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

// GetChangelogBySlug fetches one changelog entry by version/slug, returning nil when not found.
func (s *Store) GetChangelogBySlug(ctx context.Context, slug string) (*ChangelogEntry, error) {
	norm, ok := NormalizeChangelogVersion(slug)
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
	cats := input.Categories
	if len(cats) == 0 {
		cats = []string{ChangelogCategoryFeature}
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
		Slug:              input.Slug,
		Version:           input.Version,
		Categories:        cats,
		Status:            st,
		NotifyOnJoin:      notify,
		TitleJA:           input.TitleJA,
		BodyJA:            input.BodyJA,
		TitleEN:           input.TitleEN,
		BodyEN:            input.BodyEN,
		GitFromRef:        input.GitFromRef,
		GitToSHA:          input.GitToSHA,
		GitHubReleaseID:   input.GitHubReleaseID,
		GitHubReleaseURL:  input.GitHubReleaseURL,
		ReviewChannelID:   input.ReviewChannelID,
		ReviewMessageID:   input.ReviewMessageID,
		AnnounceChannelID: input.AnnounceChannelID,
		AnnounceMessageID: input.AnnounceMessageID,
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
				slug, version, category, categories_json, status, notify_on_join, publish_seq,
				title_ja, summary_ja, body_ja, title_en, summary_en, body_en,
				git_from_ref, git_to_sha, github_release_id, github_release_url,
				review_channel_id, review_message_id, announce_channel_id, announce_message_id,
				external_synced_at, published_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			RETURNING `+changelogSelectCols+`;
		`,
			ent.Slug, ent.Version, ent.PrimaryCategory(), encodeCategoriesJSON(ent.Categories), ent.Status, boolToInt(ent.NotifyOnJoin), publishSeq,
			ent.TitleJA, ent.BodyJA, ent.TitleEN, ent.BodyEN,
			ent.GitFromRef, ent.GitToSHA, ent.GitHubReleaseID, ent.GitHubReleaseURL,
			ent.ReviewChannelID, ent.ReviewMessageID, ent.AnnounceChannelID, ent.AnnounceMessageID,
			nil, publishedArg, nowUnix, nowUnix,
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

// UpsertChangelogBySlug creates or updates a changelog entry keyed by version/slug (idempotent for AI drafts & MCP).
// Returns (entry, created, prevStatus, err). Existing publish_seq / published_at and omitted optional fields
// are preserved across updates; explicit empty strings clear optional text fields.
func (s *Store) UpsertChangelogBySlug(ctx context.Context, slug string, input ChangelogSlugUpsertInput, now time.Time) (ChangelogEntry, bool, string, error) {
	normVer, ok := NormalizeChangelogVersion(slug)
	if !ok {
		return ChangelogEntry{}, false, "", fmt.Errorf("%w: version must follow Pride Versioning vX.Y.Z (e.g. v1.0.0)", ErrChangelogInvalidInput)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	var (
		result     ChangelogEntry
		created    bool
		prevStatus string
	)
	err := withImmediateTx(ctx, s.MainWriter(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+changelogSelectCols+` FROM changelog_entries WHERE slug = ?;`, normVer)
		existing, findErr := scanChangelogRow(row)
		if errors.Is(findErr, sql.ErrNoRows) {
			createIn := ChangelogUpsertInput{
				Slug:         normVer,
				Version:      normVer,
				NotifyOnJoin: input.NotifyOnJoin,
				TitleJA:      input.TitleJA,
				BodyJA:       input.BodyJA,
			}
			if input.Categories != nil {
				createIn.Categories = *input.Categories
			}
			if input.Status != nil {
				createIn.Status = *input.Status
			}
			if input.TitleEN != nil {
				createIn.TitleEN = *input.TitleEN
			}
			if input.BodyEN != nil {
				createIn.BodyEN = *input.BodyEN
			}
			if input.GitFromRef != nil {
				createIn.GitFromRef = *input.GitFromRef
			}
			if input.GitToSHA != nil {
				createIn.GitToSHA = *input.GitToSHA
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
					slug, version, category, categories_json, status, notify_on_join, publish_seq,
					title_ja, summary_ja, body_ja, title_en, summary_en, body_en,
					git_from_ref, git_to_sha, github_release_id, github_release_url,
					review_channel_id, review_message_id, announce_channel_id, announce_message_id,
					external_synced_at, published_at, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, '', ?, ?, ?, 0, '', '', '', '', '', NULL, ?, ?, ?)
				RETURNING `+changelogSelectCols+`;
			`,
				ent.Slug, ent.Version, ent.PrimaryCategory(), encodeCategoriesJSON(ent.Categories), ent.Status, boolToInt(ent.NotifyOnJoin), publishSeq,
				ent.TitleJA, ent.BodyJA, ent.TitleEN, ent.BodyEN,
				ent.GitFromRef, ent.GitToSHA,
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

		if input.RejectIfPublished && existing.Status == ChangelogStatusPublished {
			return ErrChangelogAlreadyPublished
		}
		prevStatus = existing.Status

		cur := existing
		cur.TitleJA = input.TitleJA
		cur.BodyJA = input.BodyJA
		if input.Categories != nil && len(*input.Categories) > 0 {
			cur.Categories = *input.Categories
		}
		if input.Status != nil && strings.TrimSpace(*input.Status) != "" {
			cur.Status = *input.Status
		}
		if input.NotifyOnJoin != nil {
			cur.NotifyOnJoin = *input.NotifyOnJoin
		}
		if input.TitleEN != nil {
			cur.TitleEN = *input.TitleEN
		}
		if input.BodyEN != nil {
			cur.BodyEN = *input.BodyEN
		}
		if input.GitFromRef != nil {
			cur.GitFromRef = *input.GitFromRef
		}
		if input.GitToSHA != nil {
			cur.GitToSHA = *input.GitToSHA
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
			SET version = ?, category = ?, categories_json = ?, status = ?, notify_on_join = ?, publish_seq = ?,
			    title_ja = ?, summary_ja = '', body_ja = ?, title_en = ?, summary_en = '', body_en = ?,
			    git_from_ref = ?, git_to_sha = ?, published_at = ?, updated_at = ?
			WHERE id = ?
			RETURNING `+changelogSelectCols+`;
		`,
			cur.Version, cur.PrimaryCategory(), encodeCategoriesJSON(cur.Categories), cur.Status, boolToInt(cur.NotifyOnJoin), publishSeq,
			cur.TitleJA, cur.BodyJA, cur.TitleEN, cur.BodyEN,
			cur.GitFromRef, cur.GitToSHA, publishedArg, nowUnix, existing.ID,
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
		return ChangelogEntry{}, false, "", err
	}
	return result, created, prevStatus, nil
}

func isChangelogPatchEmpty(patch ChangelogPatchInput) bool {
	return patch.Slug == nil &&
		patch.Version == nil &&
		patch.Categories == nil &&
		patch.Status == nil &&
		patch.NotifyOnJoin == nil &&
		patch.TitleJA == nil &&
		patch.BodyJA == nil &&
		patch.TitleEN == nil &&
		patch.BodyEN == nil &&
		patch.GitFromRef == nil &&
		patch.GitToSHA == nil &&
		patch.GitHubReleaseID == nil &&
		patch.GitHubReleaseURL == nil &&
		patch.ReviewChannelID == nil &&
		patch.ReviewMessageID == nil &&
		patch.AnnounceChannelID == nil &&
		patch.AnnounceMessageID == nil &&
		patch.ExternalSyncedAt == nil
}

// UpdateChangelog applies partial updates to an existing changelog entry by ID.
// Returns (updated, prevStatus, err). Returns (nil, "", nil) when no matching ID exists.
func (s *Store) UpdateChangelog(ctx context.Context, id int64, patch ChangelogPatchInput, now time.Time) (*ChangelogEntry, string, error) {
	if id <= 0 {
		return nil, "", nil
	}
	if isChangelogPatchEmpty(patch) {
		return nil, "", fmt.Errorf("%w: at least one field must be provided", ErrChangelogInvalidInput)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	nowUnix := now.Unix()

	var (
		updated    ChangelogEntry
		prevStatus string
		found      bool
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
		prevStatus = cur.Status
		if patch.RequireStatus != "" && cur.Status != patch.RequireStatus {
			if cur.Status == ChangelogStatusPublished {
				return ErrChangelogAlreadyPublished
			}
			return fmt.Errorf("%w: entry status is %q, expected %q", ErrChangelogInvalidInput, cur.Status, patch.RequireStatus)
		}

		// Keep Slug and Version unified when either is patched.
		if patch.Version != nil && patch.Slug != nil {
			cur.Version = *patch.Version
			cur.Slug = *patch.Slug
		} else if patch.Version != nil {
			cur.Version = *patch.Version
			cur.Slug = *patch.Version
		} else if patch.Slug != nil {
			cur.Slug = *patch.Slug
			cur.Version = *patch.Slug
		}
		if patch.Categories != nil {
			cur.Categories = *patch.Categories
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
		if patch.BodyJA != nil {
			cur.BodyJA = *patch.BodyJA
		}
		if patch.TitleEN != nil {
			cur.TitleEN = *patch.TitleEN
		}
		if patch.BodyEN != nil {
			cur.BodyEN = *patch.BodyEN
		}
		if patch.GitFromRef != nil {
			cur.GitFromRef = *patch.GitFromRef
		}
		if patch.GitToSHA != nil {
			cur.GitToSHA = *patch.GitToSHA
		}
		if patch.GitHubReleaseID != nil {
			cur.GitHubReleaseID = *patch.GitHubReleaseID
		}
		if patch.GitHubReleaseURL != nil {
			cur.GitHubReleaseURL = *patch.GitHubReleaseURL
		}
		if patch.ReviewChannelID != nil {
			cur.ReviewChannelID = *patch.ReviewChannelID
		}
		if patch.ReviewMessageID != nil {
			cur.ReviewMessageID = *patch.ReviewMessageID
		}
		if patch.AnnounceChannelID != nil {
			cur.AnnounceChannelID = *patch.AnnounceChannelID
		}
		if patch.AnnounceMessageID != nil {
			cur.AnnounceMessageID = *patch.AnnounceMessageID
		}
		if patch.ExternalSyncedAt != nil {
			t := patch.ExternalSyncedAt.UTC()
			cur.ExternalSyncedAt = &t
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

		var externalSyncedArg any
		if cur.ExternalSyncedAt != nil && !cur.ExternalSyncedAt.IsZero() {
			externalSyncedArg = cur.ExternalSyncedAt.Unix()
		}

		updRow := tx.QueryRowContext(ctx, `
			UPDATE changelog_entries
			SET slug = ?, version = ?, category = ?, categories_json = ?, status = ?, notify_on_join = ?, publish_seq = ?,
			    title_ja = ?, summary_ja = '', body_ja = ?, title_en = ?, summary_en = '', body_en = ?,
			    git_from_ref = ?, git_to_sha = ?, github_release_id = ?, github_release_url = ?,
			    review_channel_id = ?, review_message_id = ?, announce_channel_id = ?, announce_message_id = ?,
			    external_synced_at = ?, published_at = ?, updated_at = ?
			WHERE id = ?
			RETURNING `+changelogSelectCols+`;
		`,
			cur.Slug, cur.Version, cur.PrimaryCategory(), encodeCategoriesJSON(cur.Categories), cur.Status, boolToInt(cur.NotifyOnJoin), publishSeq,
			cur.TitleJA, cur.BodyJA, cur.TitleEN, cur.BodyEN,
			cur.GitFromRef, cur.GitToSHA, cur.GitHubReleaseID, cur.GitHubReleaseURL,
			cur.ReviewChannelID, cur.ReviewMessageID, cur.AnnounceChannelID, cur.AnnounceMessageID,
			externalSyncedArg, publishedArg, nowUnix, id,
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
		return nil, "", err
	}
	if !found {
		return nil, "", nil
	}
	return &updated, prevStatus, nil
}

// PatchChangelogSyncMeta updates external sync metadata columns without altering content or updated_at.
func (s *Store) PatchChangelogSyncMeta(ctx context.Context, id int64, patch ChangelogSyncMetaPatch) (*ChangelogEntry, error) {
	if id <= 0 {
		return nil, nil
	}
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
			return fmt.Errorf("load changelog for sync meta patch: %w", findErr)
		}

		if patch.GitFromRef != nil {
			cur.GitFromRef = *patch.GitFromRef
		}
		if patch.GitToSHA != nil {
			cur.GitToSHA = *patch.GitToSHA
		}
		if patch.GitHubReleaseID != nil {
			cur.GitHubReleaseID = *patch.GitHubReleaseID
		}
		if patch.GitHubReleaseURL != nil {
			cur.GitHubReleaseURL = *patch.GitHubReleaseURL
		}
		if patch.ReviewChannelID != nil {
			cur.ReviewChannelID = *patch.ReviewChannelID
		}
		if patch.ReviewMessageID != nil {
			cur.ReviewMessageID = *patch.ReviewMessageID
		}
		if patch.AnnounceChannelID != nil {
			cur.AnnounceChannelID = *patch.AnnounceChannelID
		}
		if patch.AnnounceMessageID != nil {
			cur.AnnounceMessageID = *patch.AnnounceMessageID
		}
		if patch.ExternalSyncedAt != nil {
			t := patch.ExternalSyncedAt.UTC()
			cur.ExternalSyncedAt = &t
		}
		if err := validateChangelogFields(&cur); err != nil {
			return err
		}

		var externalSyncedArg any
		if cur.ExternalSyncedAt != nil && !cur.ExternalSyncedAt.IsZero() {
			externalSyncedArg = cur.ExternalSyncedAt.Unix()
		}
		updRow := tx.QueryRowContext(ctx, `
			UPDATE changelog_entries
			SET git_from_ref = ?, git_to_sha = ?, github_release_id = ?, github_release_url = ?,
			    review_channel_id = ?, review_message_id = ?, announce_channel_id = ?, announce_message_id = ?,
			    external_synced_at = ?
			WHERE id = ?
			RETURNING `+changelogSelectCols+`;
		`,
			cur.GitFromRef, cur.GitToSHA, cur.GitHubReleaseID, cur.GitHubReleaseURL,
			cur.ReviewChannelID, cur.ReviewMessageID, cur.AnnounceChannelID, cur.AnnounceMessageID,
			externalSyncedArg, id,
		)
		scanned, scanErr := scanChangelogRow(updRow)
		if scanErr != nil {
			return fmt.Errorf("patch changelog sync meta: %w", scanErr)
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
