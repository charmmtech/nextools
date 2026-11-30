package scopes

import (
	"slices"
	"testing"

	commonv1 "buf.build/gen/go/charmmtech/common/protocolbuffers/go/charmmtech/common/v1"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type item struct {
	ID    uint
	Name  string
	Email string
	Note  *string
}

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	// SQLite by default; set TEST_POSTGRES_DSN to run the same checks against Postgres.
	dialector := sqlite.Open(":memory:")
	if dsn := os.Getenv("TEST_POSTGRES_DSN"); dsn != "" {
		dialector = postgres.Open(dsn)
	}
	db, err := gorm.Open(dialector, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Migrator().DropTable(&item{})
	if err := db.AutoMigrate(&item{}); err != nil {
		t.Fatal(err)
	}
	note := "50% off"
	for _, it := range []*item{
		{Name: "Samsung Galaxy", Email: "sales@samsung.example"},
		{Name: "Apple iPhone", Email: "hello@apple.example", Note: &note},
		{Name: "Samsung Tab", Email: "tabs@samsung.example"},
		{Name: "Nokia", Email: "n@nokia.example"},
		{Name: "Tecno Spark", Email: "spark@tecno.example"},
	} {
		if err := db.Create(it).Error; err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func names(items []*item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.Name)
	}
	return out
}

func TestPaginateAndSearch(t *testing.T) {
	db := testDB(t)

	// No request: everything, in the default order, no page details.
	var all []*item
	page, err := Paginate(db.Model(&item{}), nil, "name asc", &all)
	if err != nil || page != nil || len(all) != 5 || all[0].Name != "Apple iPhone" {
		t.Fatalf("full list = %v %v %v", names(all), page, err)
	}

	// Page 2 of 2 per page.
	var second []*item
	page, err = Paginate(db.Model(&item{}), &commonv1.PageRequest{Page: 2, Limit: 2}, "name asc", &second)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(second), []string{"Samsung Galaxy", "Samsung Tab"}) ||
		page.GetTotalItems() != 5 || page.GetTotalPages() != 3 || page.GetPage() != 2 || page.GetLimit() != 2 {
		t.Fatalf("page 2 = %v %+v", names(second), page)
	}

	// Search: every word must match one of the columns, any case.
	for query, want := range map[string][]string{
		"samsung":         {"Samsung Galaxy", "Samsung Tab"},
		"SAMSUNG tab":     {"Samsung Tab"},
		"apple.example":   {"Apple iPhone"},
		"50%":             {"Apple iPhone"}, // % is literal
		"_":               nil,              // so is _
		"samsung nothing": nil,
		"":                {"Apple iPhone", "Nokia", "Samsung Galaxy", "Samsung Tab", "Tecno Spark"},
	} {
		var found []*item
		page, err := Paginate(db.Model(&item{}).Scopes(WithSearchScope(query, "name", "email", "note")), &commonv1.PageRequest{}, "name asc", &found)
		if err != nil {
			t.Fatalf("%q: %v", query, err)
		}
		if !slices.Equal(names(found), want) || page.GetTotalItems() != int32(len(want)) {
			t.Errorf("search %q = %v (total %d), want %v", query, names(found), page.GetTotalItems(), want)
		}
	}

	// Sorting: a plain column is honoured, anything else falls back to the default.
	var sorted []*item
	if _, err := Paginate(db.Model(&item{}), &commonv1.PageRequest{Sort: "name", Direction: commonv1.SortDirection_SORT_DIRECTION_DESC, Limit: 1}, "id asc", &sorted); err != nil || sorted[0].Name != "Tecno Spark" {
		t.Fatalf("sort by name desc = %v %v", names(sorted), err)
	}
	if _, err := Paginate(db.Model(&item{}), &commonv1.PageRequest{Sort: "name; DROP TABLE items", Limit: 1}, "id asc", &sorted); err != nil || sorted[0].Name != "Samsung Galaxy" {
		t.Fatalf("unsafe sort = %v %v", names(sorted), err)
	}
}

func TestNormalizePage(t *testing.T) {
	for _, c := range []struct {
		in          *commonv1.PageRequest
		page, limit int32
	}{
		{nil, 1, DefaultPageLimit},
		{&commonv1.PageRequest{Page: -3, Limit: 0}, 1, DefaultPageLimit},
		{&commonv1.PageRequest{Page: 4, Limit: 5000}, 4, MaxPageLimit},
	} {
		if p, l := NormalizePage(c.in); p != c.page || l != c.limit {
			t.Errorf("NormalizePage(%v) = %d, %d", c.in, p, l)
		}
	}
	if got := NewPageResponse(&commonv1.PageRequest{Limit: 10}, 0); got.GetTotalPages() != 0 || got.GetPage() != 1 {
		t.Errorf("empty page = %+v", got)
	}
}
