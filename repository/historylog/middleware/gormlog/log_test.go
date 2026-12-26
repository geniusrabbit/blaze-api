package gormlog

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"github.com/geniusrabbit/blaze-api/repository/historylog"
	historylogModels "github.com/geniusrabbit/blaze-api/repository/historylog/models"
)

type logItem struct {
	ID          uint64 `gorm:"primaryKey"`
	Name        string `gorm:"uniqueIndex"`
	AccessToken string
	Password    string
	Internal    string `historylog:"-"`
}

// logDoc has a string key, a soft delete and a serialized column.
type logDoc struct {
	ID        uuid.UUID `gorm:"primaryKey"`
	Title     string
	Balance   int64
	Tags      []string `gorm:"serializer:json"`
	Email     string
	TokenKind string `historylog:"allow"`
	Note      string `historylog:"redact"`
	DeletedAt gorm.DeletedAt
}

// logLink has a composite key, like the join tables.
type logLink struct {
	LeftID  uint64 `gorm:"primaryKey;autoIncrement:false"`
	RightID uint64 `gorm:"primaryKey;autoIncrement:false"`
	Kind    string
}

func newLogDB(t *testing.T, opts ...Option) *gorm.DB {
	t.Helper()
	return newLogDBConfig(t, &gorm.Config{SkipDefaultTransaction: true}, opts...)
}

func newLogDBConfig(t *testing.T, conf *gorm.Config, opts ...Option) *gorm.DB {
	t.Helper()
	conf.Logger = logger.Discard
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())), conf)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	// One connection: the old code wrote history through another connection
	// and deadlocked inside a transaction.
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&logItem{}, &logDoc{}, &logLink{}, &historylogModels.HistoryAction{}); err != nil {
		t.Fatal(err)
	}
	if err := Register(db, opts...); err != nil {
		t.Fatal(err)
	}
	return db
}

func historyRows(t *testing.T, db *gorm.DB) []historylogModels.HistoryAction {
	t.Helper()
	var rows []historylogModels.HistoryAction
	if err := db.Order("action_at, rowid").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestHistoryLogCreateAndRedaction(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	item := &logItem{Name: "a", AccessToken: "tok-123", Password: "pw-123", Internal: "x"}
	if err := db.Create(item).Error; err != nil {
		t.Fatal(err)
	}
	rows := historyRows(t, db)
	if len(rows) != 1 || rows[0].Name != "create" || rows[0].ObjectID != item.ID {
		t.Fatalf("rows = %+v", rows)
	}
	data := rows[0].DataMap()
	// Before the fix only "password"/"secret" columns were skipped: tokens were stored
	for _, col := range []string{"access_token", "password", "internal"} {
		if _, ok := data[col]; ok {
			t.Errorf("history data contains %q: %v", col, data)
		}
	}
	if data["name"] != "a" {
		t.Errorf("history data = %v, want the name", data)
	}
}

func TestHistoryLogRollbackLeavesNoHistory(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	done := make(chan error, 1)
	go func() {
		done <- db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&logItem{Name: "rolled-back"}).Error; err != nil {
				return err
			}
			return errors.New("rollback")
		})
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "rollback" {
			t.Fatalf("transaction error = %v, want the rollback", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transaction deadlocked: history was written through another connection")
	}
	if rows := historyRows(t, db); len(rows) != 0 {
		t.Fatalf("history of a rolled-back change: %+v", rows)
	}

	// Committed transactions keep their history
	if err := db.Transaction(func(tx *gorm.DB) error { return tx.Create(&logItem{Name: "kept"}).Error }); err != nil {
		t.Fatal(err)
	}
	if rows := historyRows(t, db); len(rows) != 1 {
		t.Fatalf("rows = %+v, want one", rows)
	}
}

func TestHistoryLogSkipsFailedAndNoopStatements(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	if err := db.Create(&logItem{Name: "dup"}).Error; err != nil {
		t.Fatal(err)
	}
	// Unique violation: the old update/delete hooks ran before the statement
	_ = db.Create(&logItem{Name: "dup"}).Error
	if err := db.Model(&logItem{}).Where("name = ?", "missing").Update("name", "x").Error; err != nil {
		t.Fatal(err)
	}
	if rows := historyRows(t, db); len(rows) != 1 {
		t.Fatalf("rows = %+v, want only the successful create", rows)
	}
}

func TestHistoryLogPrimaryKeyFromContext(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	item := &logItem{Name: "del"}
	if err := db.Create(item).Error; err != nil {
		t.Fatal(err)
	}
	// Delete by condition: the value has no PK, so it comes from the context
	ctx := historylog.WithPK(context.Background(), item.ID)
	if err := db.WithContext(ctx).Delete(&logItem{}, item.ID).Error; err != nil {
		t.Fatal(err)
	}
	rows := historyRows(t, db)
	if len(rows) != 2 || rows[1].Name != "delete" || rows[1].ObjectID != item.ID {
		t.Fatalf("rows = %+v, want a delete of object %d", rows, item.ID)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// lastRows returns the entries written after the first n.
func lastRows(t *testing.T, db *gorm.DB, skip, want int) []historylogModels.HistoryAction {
	t.Helper()
	rows := historyRows(t, db)
	if len(rows) != skip+want {
		t.Fatalf("got %d entries, want %d: %+v", len(rows)-skip, want, rows)
	}
	return rows[skip:]
}

func TestHistoryLogUpdateDiff(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	item := &logItem{Name: "a", Password: "old-pw", Internal: "x"}
	must(t, db.Create(item).Error)
	// A partial update: the model has no values of the other columns
	must(t, db.Updates(&logItem{ID: item.ID, Password: "new-pw", Internal: "y"}).Error)
	must(t, db.Model(&logItem{ID: item.ID}).Update("name", "b").Error)

	rows := lastRows(t, db, 1, 2)
	if got := rows[0].DataMap()["name"]; got != "a" {
		t.Errorf("data.name = %v, want the stored value", got)
	}
	changes := rows[0].ChangesMap()
	if len(changes) != 1 || changes["password"] != (historylogModels.FieldChange{Redacted: true}) {
		t.Errorf("changes = %+v, want only the redacted password", changes)
	}
	changes = rows[1].ChangesMap()
	if len(changes) != 1 || changes["name"].Old != "a" || changes["name"].New != "b" {
		t.Errorf("changes = %+v, want the name", changes)
	}
}

func TestHistoryLogStringKeyAndTags(t *testing.T) {
	t.Parallel()

	db := newLogDB(t, WithRedactedColumns("Email"))
	doc := &logDoc{ID: uuid.New(), Title: "t", Balance: 10, Tags: []string{"a"}, Email: "a@example.com", TokenKind: "jwt", Note: "n"}
	must(t, db.Create(doc).Error)
	must(t, db.Model(doc).Updates(map[string]any{
		"balance": gorm.Expr("balance - ?", 3), "email": "b@example.com", "note": "m",
	}).Error)
	must(t, db.Model(&logDoc{ID: doc.ID}).Select("tags").Updates(&logDoc{Tags: []string{"a", "b"}}).Error)
	must(t, db.Delete(&logDoc{}, "id = ?", doc.ID).Error)

	rows := lastRows(t, db, 0, 4)
	for _, row := range rows {
		if row.ObjectIDs != doc.ID.String() {
			t.Errorf("%s: object = %q, want %s", row.Name, row.ObjectIDs, doc.ID)
		}
		for _, col := range []string{"email", "note"} {
			if _, ok := row.DataMap()[col]; ok {
				t.Errorf("%s: data contains %s", row.Name, col)
			}
		}
		if row.DataMap()["token_kind"] != "jwt" {
			t.Errorf("%s: the allowed column is missing", row.Name)
		}
	}
	changes := rows[1].ChangesMap()
	if changes["balance"].Old != 10.0 || changes["balance"].New != 7.0 {
		t.Errorf("balance = %+v, want the values around the expression", changes["balance"])
	}
	if !changes["email"].Redacted || !changes["note"].Redacted || changes["email"].New != nil {
		t.Errorf("changes = %+v, want redacted email and note", changes)
	}
	if tags := fmt.Sprint(rows[2].ChangesMap()["tags"]); tags != "{[a] [a b] false}" {
		t.Errorf("tags = %s", tags)
	}
	// The soft-deleted object keeps its last state
	if rows[3].Name != "delete" || rows[3].DataMap()["balance"] != 7.0 {
		t.Errorf("delete = %+v", rows[3])
	}
}

func TestHistoryLogBulk(t *testing.T) {
	t.Parallel()

	db := newLogDB(t, WithMaxRows(3))
	must(t, db.Create([]*logItem{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}).Error)
	created := lastRows(t, db, 0, 4)
	must(t, db.Model(&logItem{}).Where("name IN ?", []string{"a", "b"}).Update("access_token", "zzz").Error)
	updated := lastRows(t, db, 4, 2)
	if updated[0].ObjectID != created[0].ObjectID || updated[1].ObjectID != created[1].ObjectID {
		t.Errorf("updated = %+v", updated)
	}

	// Over the limit: one summary, without the sensitive value
	must(t, db.Model(&logItem{}).Where("1 = 1").
		Updates(map[string]any{"access_token": "qqq", "internal": "hidden"}).Error)
	sum := lastRows(t, db, 6, 1)[0]
	if data := fmt.Sprint(sum.DataMap()); sum.ObjectIDs != "" ||
		data != "map[assigned:map[access_token:map[new:<nil> old:<nil> redacted:true]] rows_affected:4]" {
		t.Errorf("summary = %+v, data = %s", sum, data)
	}

	must(t, db.Where("name > ?", "b").Delete(&logItem{}).Error)
	if rows := lastRows(t, db, 7, 2); rows[0].DataMap()["name"] != "c" || rows[1].DataMap()["name"] != "d" {
		t.Errorf("deleted = %+v", rows)
	}
}

func TestHistoryLogUpsert(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	must(t, db.Create(&logLink{LeftID: 1, RightID: 0, Kind: "x"}).Error)

	// gorm saves the join rows of an association this way
	links := func(kind string, rights ...uint64) (list []logLink) {
		for _, right := range rights {
			list = append(list, logLink{LeftID: 1, RightID: right, Kind: kind})
		}
		return list
	}
	list := links("y", 0, 2)
	must(t, db.Clauses(clause.OnConflict{DoNothing: true}).Create(&list).Error)
	if row := lastRows(t, db, 1, 1)[0]; row.Name != "create" || row.ObjectIDs != "1:2" {
		t.Errorf("row = %+v, want only the new link", row)
	}

	list = links("z", 2, 3)
	must(t, db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&list).Error)
	rows := lastRows(t, db, 2, 2)
	if rows[0].Name != "create" || rows[0].ObjectIDs != "1:3" {
		t.Errorf("row = %+v, want the new link", rows[0])
	}
	if kind := rows[1].ChangesMap()["kind"]; rows[1].Name != "update" || kind.Old != "y" || kind.New != "z" {
		t.Errorf("row = %+v, want the update of the link", rows[1])
	}
}

func TestHistoryLogErrors(t *testing.T) {
	t.Parallel()

	for _, skipTx := range []bool{true, false} {
		for _, strict := range []bool{true, false} {
			t.Run(fmt.Sprintf("strict=%v,skipDefaultTransaction=%v", strict, skipTx), func(t *testing.T) {
				var opts []Option
				if strict {
					opts = append(opts, WithStrict())
				}
				db := newLogDBConfig(t, &gorm.Config{SkipDefaultTransaction: skipTx}, opts...)
				item := &logItem{Name: "a"}
				must(t, db.Create(item).Error)
				lastRows(t, db, 0, 1)
				must(t, db.Migrator().DropTable(&historylogModels.HistoryAction{}))

				for _, inTx := range []bool{false, true} {
					update := func(tx *gorm.DB) error {
						return tx.Model(&logItem{ID: item.ID}).Update("name", fmt.Sprintf("tx=%v", inTx)).Error
					}
					var err error
					if inTx {
						err = db.Transaction(update)
					} else {
						err = update(db)
					}
					if (err != nil) != strict {
						t.Errorf("inTx=%v: error = %v", inTx, err)
					}
					var got logItem
					must(t, db.First(&got, item.ID).Error)
					if changed := got.Name != "a"; changed == strict {
						t.Errorf("inTx=%v: name = %q", inTx, got.Name)
					}
				}
			})
		}
	}
}

// A service may run the new version before migration 016.
func TestHistoryLogWithoutChangesColumn(t *testing.T) {
	t.Parallel()

	for _, strict := range []bool{true, false} {
		t.Run(fmt.Sprintf("strict=%v", strict), func(t *testing.T) {
			var opts []Option
			if strict {
				opts = append(opts, WithStrict())
			}
			db := newLogDB(t, opts...)
			must(t, db.Migrator().DropColumn(&historylogModels.HistoryAction{}, changesColumn))

			item := &logItem{Name: "a"}
			must(t, db.Create(item).Error)
			must(t, db.Transaction(func(tx *gorm.DB) error {
				return tx.Model(item).Update("name", "b").Error
			}))
			rows := historyRows(t, db)
			if len(rows) != 2 || rows[1].DataMap()["name"] != "b" || rows[1].ChangesMap() != nil {
				t.Fatalf("history = %+v", rows)
			}
		})
	}
}

// The column is noticed without a restart.
func TestHistoryLogFindsChangesColumnLater(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	must(t, db.Migrator().DropColumn(&historylogModels.HistoryAction{}, changesColumn))
	l := &recorder{config: newConfig(nil)}
	if l.changesSupported(db, db) {
		t.Fatal("the column doesn't exist")
	}
	must(t, db.Migrator().AddColumn(&historylogModels.HistoryAction{}, changesColumn))
	if l.changesSupported(db, db) {
		t.Fatal("checked again too early")
	}
	l.nextCheckAt.Store(0)
	if !l.changesSupported(db, db) {
		t.Fatal("the column was not found")
	}
}

func TestHistoryLogIgnoredTables(t *testing.T) {
	t.Parallel()

	db := newLogDB(t, WithIgnoredTables("log_items"))
	must(t, db.Create(&logItem{Name: "a"}).Error)
	must(t, db.Model(&logItem{}).Where("name = ?", "a").Update("name", "b").Error)
	must(t, db.Where("name = ?", "b").Delete(&logItem{}).Error)
	lastRows(t, db, 0, 0)
}

// Conditions of composite keys must not leak to the other conditions of the query.
func TestHistoryLogCompositeKeyChange(t *testing.T) {
	t.Parallel()

	db := newLogDB(t)
	must(t, db.Create([]*logLink{{LeftID: 1, RightID: 2}, {LeftID: 1, RightID: 3}, {LeftID: 2, RightID: 2}}).Error)
	must(t, db.Model(&logLink{LeftID: 1, RightID: 3}).Where("kind = ?", "").Update("kind", "x").Error)
	if row := lastRows(t, db, 3, 1)[0]; row.ObjectIDs != "1:3" || row.ChangesMap()["kind"].New != "x" {
		t.Errorf("row = %+v", row)
	}
	// Two alternatives in the condition of the caller
	must(t, db.Where("kind = ?", "x").Or("left_id = ?", 2).Delete(&logLink{}).Error)
	rows := lastRows(t, db, 4, 2)
	if rows[0].ObjectIDs != "1:3" || rows[1].ObjectIDs != "2:2" {
		t.Errorf("rows = %+v", rows)
	}
}
