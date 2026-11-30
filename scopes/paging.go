package scopes

import (
	"math"
	"regexp"
	"strings"
	"unicode/utf8"

	commonv1 "buf.build/gen/go/charmmtech/common/protocolbuffers/go/charmmtech/common/v1"
	"gorm.io/gorm"
)

// Paging defaults shared by every service.
const (
	DefaultPageLimit = 20
	MaxPageLimit     = 100

	maxSearchWords      = 6
	maxSearchWordLength = 64
)

// sortColumn is what a client may sort by: a plain column name, optionally table-qualified. The sort
// field ends up in ORDER BY as raw SQL, so anything else is ignored.
var sortColumn = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// NormalizePage returns the page number and size a request asks for, with the defaults applied:
// page 1, 20 per page, at most 100 per page.
func NormalizePage(req *commonv1.PageRequest) (page, limit int32) {
	page, limit = req.GetPage(), req.GetLimit()
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = DefaultPageLimit
	}
	if limit > MaxPageLimit {
		limit = MaxPageLimit
	}
	return page, limit
}

// orderBy is the ORDER BY for a request: its sort field and direction when the field is a plain
// column name, otherwise defaultOrder (e.g. "name asc").
func orderBy(req *commonv1.PageRequest, defaultOrder string) string {
	sort := req.GetSort()
	if sort == "" || !sortColumn.MatchString(sort) {
		return defaultOrder
	}
	if req.GetDirection() == commonv1.SortDirection_SORT_DIRECTION_ASC {
		return sort + " asc"
	}
	return sort + " desc"
}

// SearchWords splits a search box's text into lower-case words, without duplicates, at most 6 words
// of at most 64 characters each.
func SearchWords(query string) []string {
	seen := map[string]bool{}
	var words []string
	for _, word := range strings.Fields(strings.ToLower(query)) {
		if utf8.RuneCountInString(word) > maxSearchWordLength {
			word = string([]rune(word)[:maxSearchWordLength])
		}
		if seen[word] {
			continue
		}
		seen[word] = true
		words = append(words, word)
		if len(words) == maxSearchWords {
			break
		}
	}
	return words
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ContainsPattern is a LIKE pattern matching text that contains word anywhere, with LIKE's wildcard
// characters in word matched literally. Use it with `LIKE ? ESCAPE '\'`.
func ContainsPattern(word string) string {
	return "%" + likeEscaper.Replace(strings.ToLower(word)) + "%"
}

// WithSearchScope keeps the rows matching a search: every word has to appear, ignoring case, in at
// least one of the columns. Columns are SQL expressions written by the service ("brands.name",
// "users.first_name || ' ' || users.last_name"), never text from the client. An empty search keeps
// every row.
func WithSearchScope(query string, columns ...string) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if len(columns) == 0 {
			return db
		}
		for _, word := range SearchWords(query) {
			pattern := ContainsPattern(word)
			conditions := make([]string, len(columns))
			args := make([]any, len(columns))
			for i, column := range columns {
				conditions[i] = "LOWER(COALESCE(CAST(" + column + " AS TEXT), '')) LIKE ? ESCAPE '\\'"
				args[i] = pattern
			}
			db = db.Where("("+strings.Join(conditions, " OR ")+")", args...)
		}
		return db
	}
}

// NewPageResponse describes the page a request got, given how many items match in total.
func NewPageResponse(req *commonv1.PageRequest, total int64) *commonv1.PageResponse {
	page, limit := NormalizePage(req)
	return &commonv1.PageResponse{
		Page:       page,
		Limit:      limit,
		TotalItems: int32(min(total, math.MaxInt32)),
		TotalPages: int32((total + int64(limit) - 1) / int64(limit)),
	}
}

// Paginate runs a list query one page at a time. It counts every row the query matches, then loads
// the requested page into dest, ordered by the request's sort field or defaultOrder ("name asc").
// Apply filters and WithSearchScope to tx first.
//
// With a nil request it loads everything (ordered by defaultOrder) and returns a nil PageResponse, so
// list calls can page only when the caller asks to and keep returning full lists otherwise.
func Paginate[T any](tx *gorm.DB, req *commonv1.PageRequest, defaultOrder string, dest *[]T) (*commonv1.PageResponse, error) {
	if req == nil {
		return nil, tx.Order(defaultOrder).Find(dest).Error
	}

	var total int64
	if err := tx.Session(&gorm.Session{}).Model(dest).Count(&total).Error; err != nil {
		return nil, err
	}

	page, limit := NormalizePage(req)
	err := tx.Session(&gorm.Session{}).
		Order(orderBy(req, defaultOrder)).
		Limit(int(limit)).
		Offset(int((page - 1) * limit)).
		Find(dest).Error
	if err != nil {
		return nil, err
	}
	return NewPageResponse(req, total), nil
}
