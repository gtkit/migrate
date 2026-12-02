package migrations

import (
	"gorm.io/gorm/schema"
	"slices"
	"sync"
	"testing"
)

func TestFrozenSchema(t *testing.T) {
	s, err := schema.Parse(&generatedSnapshot{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Table != "user_profiles" || !slices.Equal(s.DBNames, []string{"id", "audit_created_at", "audit_deleted_at", "user_id", "last_login"}) {
		t.Fatalf("table=%s columns=%v", s.Table, s.DBNames)
	}
	rel := s.Relationships.Relations["Account"]
	if rel == nil || rel.Type != schema.BelongsTo || rel.FieldSchema.Table != "customers" || len(rel.References) != 1 {
		t.Fatalf("account relation = %+v", rel)
	}
	ref := rel.References[0]
	if ref.ForeignKey.DBName != "user_id" || ref.PrimaryKey.DBName != "id" || !ref.ForeignKey.NotNull {
		t.Errorf("foreign key = %+v", ref)
	}
	back := rel.FieldSchema.Relationships.Relations["Profile"]
	if back == nil || back.FieldSchema != s || rel.FieldSchema.LookUpField("State").DataType != schema.Int {
		t.Error("association cycle or enum lost")
	}
	addresses := rel.FieldSchema.Relationships.Relations["Addresses"]
	if addresses == nil || addresses.Type != schema.HasMany || addresses.FieldSchema.Table != "addresses" || len(addresses.References) != 1 || addresses.References[0].ForeignKey.DBName != "account_id" {
		t.Fatalf("inferred address foreign key = %+v", addresses)
	}
}
