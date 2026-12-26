// Package gormlog writes the history of the objects changed through GORM.
//
// Statements with a model are covered: Create, Save, Update(s) and Delete,
// including the ones by condition and the join tables of associations. Raw SQL
// (db.Exec) and changes made by the database itself (ON DELETE CASCADE,
// triggers) are not visible to GORM and leave no history.
package gormlog

import (
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	"github.com/demdxx/gocast/v2"
	"github.com/geniusrabbit/gosql/v2"
	"github.com/google/uuid"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/geniusrabbit/blaze-api/pkg/context/ctxlogger"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	"github.com/geniusrabbit/blaze-api/pkg/requestid"
	"github.com/geniusrabbit/blaze-api/repository/historylog"
	historylogModels "github.com/geniusrabbit/blaze-api/repository/historylog/models"
)

// Default action names, see historylog.WithAction.
const (
	actionCreate = "create"
	actionUpdate = "update"
	actionDelete = "delete"
)

const (
	stateKey      = "historylog:state"
	startedTxKey  = "historylog:started_transaction"
	savepointName = "historylog"
	commitName    = "gorm:commit_or_rollback_transaction"

	changesColumn       = "changes"
	columnCheckInterval = time.Minute

	insertBatch  = 100
	maxKeyLength = 255 // history_actions.object_ids
)

var historyType = reflect.TypeFor[historylogModels.HistoryAction]()

// Register gorm callbacks for history log.
//
// The rows are read before and after an update, so the entry has both the new
// state and the changed columns. The history is written through the connection
// or transaction of the statement, before its commit: a rolled-back, failed or
// no-op statement leaves no history.
func Register(db *gorm.DB, opts ...Option) (err error) {
	l := &recorder{config: newConfig(opts)}
	cb := db.Callback()

	if l.strict {
		err = multierr.Append(err, cb.Create().Before("*").Register("historylog:begin", begin))
		err = multierr.Append(err, cb.Update().Before("*").Register("historylog:begin", begin))
		err = multierr.Append(err, cb.Delete().Before("*").Register("historylog:begin", begin))
	}

	err = multierr.Append(err, cb.Create().Before("gorm:create").Register("historylog:before_create", l.beforeCreate))
	err = multierr.Append(err, cb.Update().Before("gorm:update").Register("historylog:before_update", l.beforeUpdate))
	err = multierr.Append(err, cb.Delete().Before("gorm:delete").Register("historylog:before_delete", l.beforeDelete))

	// After("gorm:create") alone would put the callback behind the commit
	err = multierr.Append(err, cb.Create().After("gorm:create").Before(commitName).Register("historylog:create", l.afterCreate))
	err = multierr.Append(err, cb.Update().After("gorm:update").Before(commitName).Register("historylog:update", l.afterUpdate))
	err = multierr.Append(err, cb.Delete().After("gorm:delete").Before(commitName).Register("historylog:delete", l.afterDelete))

	if l.strict {
		err = multierr.Append(err, cb.Create().After("*").Register("historylog:commit", commit))
		err = multierr.Append(err, cb.Update().After("*").Register("historylog:commit", commit))
		err = multierr.Append(err, cb.Delete().After("*").Register("historylog:commit", commit))
	}
	return err
}

// begin starts a transaction unless the statement is already in one.
func begin(cdb *gorm.DB) {
	if cdb.Error != nil || cdb.DryRun || inTransaction(cdb) {
		return
	}
	tx := cdb.Begin()
	if tx.Error != nil {
		_ = cdb.AddError(tx.Error)
		return
	}
	cdb.Statement.ConnPool = tx.Statement.ConnPool
	cdb.InstanceSet(startedTxKey, true)
}

func commit(cdb *gorm.DB) {
	if _, ok := cdb.InstanceGet(startedTxKey); !ok {
		return
	}
	if cdb.Error != nil {
		cdb.Rollback()
	} else {
		cdb.Commit()
	}
	cdb.Statement.ConnPool = cdb.ConnPool
}

func inTransaction(cdb *gorm.DB) bool {
	_, ok := cdb.Statement.ConnPool.(gorm.TxCommitter)
	return ok
}

type recorder struct {
	*config

	// The changes column appeared in migration 016. A service that upgrades the
	// library before its database keeps the history, without the changes.
	hasChanges  atomic.Bool
	nextCheckAt atomic.Int64
}

// changesSupported reports whether history_actions has the changes column. A
// missing one is looked for again once in a while: no restart is needed after
// the migration.
func (l *recorder) changesSupported(cdb, tx *gorm.DB) bool {
	if l.hasChanges.Load() {
		return true
	}
	now, next := time.Now().UnixNano(), l.nextCheckAt.Load()
	if now < next {
		return false
	}
	if tx.Migrator().HasColumn(&historylogModels.HistoryAction{}, changesColumn) {
		l.hasChanges.Store(true)
		return true
	}
	if l.nextCheckAt.CompareAndSwap(next, now+int64(columnCheckInterval)) {
		ctxlogger.Get(cdb.Statement.Context).Warn(
			"history log: history_actions has no column \"changes\", old and new values are not stored: apply migration 016_history_actions_changes")
	}
	return false
}

// state is passed from the callback before the statement to the one after it.
type state struct {
	// rows before the statement. Empty if there are more than maxRows of them.
	rows []row
	// doNothing is set for an upsert that leaves the existing rows as they are.
	doNothing bool
}

func getState(cdb *gorm.DB) *state {
	if v, ok := cdb.InstanceGet(stateKey); ok {
		return v.(*state)
	}
	return &state{}
}

func (l *recorder) skip(cdb *gorm.DB) bool {
	stmt := cdb.Statement
	if cdb.Error != nil || cdb.DryRun || stmt.Schema == nil || stmt.Schema.ModelType == historyType {
		return true
	}
	_, ignored := l.ignored[stmt.Table]
	return ignored
}

// beforeCreate finds the rows that an upsert is going to meet: without it a
// skipped insert (DO NOTHING) or an update would be logged as a create.
func (l *recorder) beforeCreate(cdb *gorm.DB) {
	if l.skip(cdb) {
		return
	}
	onConflict, ok := cdb.Statement.Clauses["ON CONFLICT"].Expression.(clause.OnConflict)
	if !ok {
		return
	}
	st := &state{doNothing: onConflict.DoNothing}
	keys := modelKeys(cdb.Statement, cdb.Statement.ReflectValue)
	l.isolated(cdb, "read the rows before the upsert", func(tx *gorm.DB) (err error) {
		st.rows, err = l.fetchByKeys(tx, cdb.Statement, keys)
		return err
	})
	cdb.InstanceSet(stateKey, st)
}

// beforeUpdate and beforeDelete mirror the conditions that gorm adds from the
// value of the model.
func (l *recorder) beforeUpdate(cdb *gorm.DB) {
	if l.skip(cdb) {
		return
	}
	var (
		stmt  = cdb.Statement
		conds []clause.Expression
	)
	if rv := reflect.Indirect(stmt.ReflectValue); rv.Kind() == reflect.Struct {
		for _, field := range stmt.Schema.PrimaryFields {
			if value, isZero := field.ValueOf(stmt.Context, rv); !isZero {
				conds = append(conds, clause.Eq{Column: clause.Column{Table: stmt.Table, Name: field.DBName}, Value: value})
			}
		}
	} else if keys := modelKeys(stmt, rv); len(keys) > 0 {
		conds = append(conds, keysCondition(stmt, keys))
	}
	l.beforeChange(cdb, conds)
}

func (l *recorder) beforeDelete(cdb *gorm.DB) {
	if l.skip(cdb) {
		return
	}
	var (
		stmt  = cdb.Statement
		conds []clause.Expression
	)
	if keys := modelKeys(stmt, stmt.ReflectValue); len(keys) > 0 {
		conds = append(conds, keysCondition(stmt, keys))
	}
	if stmt.Model != nil && stmt.Dest != stmt.Model && stmt.ReflectValue.CanAddr() {
		if keys := modelKeys(stmt, reflect.ValueOf(stmt.Model)); len(keys) > 0 {
			conds = append(conds, keysCondition(stmt, keys))
		}
	}
	l.beforeChange(cdb, conds)
}

// beforeChange reads the rows that the statement is going to affect.
func (l *recorder) beforeChange(cdb *gorm.DB, conds []clause.Expression) {
	stmt := cdb.Statement
	if len(stmt.Schema.PrimaryFields) == 0 {
		return
	}
	if where, ok := stmt.Clauses["WHERE"].Expression.(clause.Where); ok && len(where.Exprs) > 0 {
		conds = append(conds, clause.And(where.Exprs...))
	}
	if len(conds) == 0 && !cdb.AllowGlobalUpdate {
		return // gorm refuses such a statement
	}

	st := &state{}
	l.isolated(cdb, "read the rows before the change", func(tx *gorm.DB) error {
		query := selectQuery(tx, stmt)
		if len(conds) > 0 {
			query = query.Clauses(clause.Where{Exprs: conds})
		}
		if inTransaction(cdb) && supportsRowLock(cdb) {
			query = query.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate})
		}
		rows, err := fetch(query.Limit(l.maxRows+1), stmt)
		if len(rows) > l.maxRows {
			return nil
		}
		st.rows = rows
		return err
	})
	cdb.InstanceSet(stateKey, st)
}

func (l *recorder) afterCreate(cdb *gorm.DB) {
	if l.skip(cdb) || cdb.RowsAffected == 0 {
		return
	}
	var (
		stmt    = cdb.Statement
		st      = getState(cdb)
		entries []*historylogModels.HistoryAction
		updated [][]any

		existing = make(map[string]row, len(st.rows))
	)
	for _, r := range st.rows {
		existing[r.key] = r
	}
	eachStruct(stmt.ReflectValue, func(rv reflect.Value) {
		r := snapshot(stmt.Context, stmt.Schema, rv)
		if r.key == "" {
			return
		}
		if _, exists := existing[r.key]; exists {
			if !st.doNothing {
				updated = append(updated, r.keys)
			}
			return
		}
		entries = append(entries, l.entry(cdb, actionCreate, r, l.data(stmt.Schema, r), nil))
	})
	if len(updated) > 0 {
		l.isolated(cdb, "read the rows after the upsert", func(tx *gorm.DB) error {
			after, err := l.fetchByKeys(tx, stmt, updated)
			for _, r := range after {
				entries = append(entries, l.entry(cdb, actionUpdate, r,
					l.data(stmt.Schema, r), l.diff(stmt.Schema, existing[r.key], r)))
			}
			return err
		})
	}
	if len(entries) == 0 && len(st.rows) == 0 {
		// Created from a map, or the model has no primary key
		entries = append(entries, l.summary(cdb, actionCreate))
	}
	l.write(cdb, entries)
}

func (l *recorder) afterUpdate(cdb *gorm.DB) {
	if l.skip(cdb) || cdb.RowsAffected == 0 {
		return
	}
	var (
		stmt    = cdb.Statement
		st      = getState(cdb)
		entries []*historylogModels.HistoryAction
	)
	if len(st.rows) == 0 {
		l.write(cdb, append(entries, l.summary(cdb, actionUpdate)))
		return
	}
	keys := make([][]any, 0, len(st.rows))
	for _, r := range st.rows {
		keys = append(keys, r.keys)
	}
	after := map[string]row{}
	l.isolated(cdb, "read the rows after the update", func(tx *gorm.DB) error {
		rows, err := l.fetchByKeys(tx, stmt, keys)
		for _, r := range rows {
			after[r.key] = r
		}
		return err
	})
	for _, before := range st.rows {
		r, ok := after[before.key]
		if !ok {
			// The update changed the primary key: only the old state is known
			entries = append(entries, l.entry(cdb, actionUpdate, before, l.data(stmt.Schema, before), nil))
			continue
		}
		entries = append(entries, l.entry(cdb, actionUpdate, r,
			l.data(stmt.Schema, r), l.diff(stmt.Schema, before, r)))
	}
	l.write(cdb, entries)
}

func (l *recorder) afterDelete(cdb *gorm.DB) {
	if l.skip(cdb) || cdb.RowsAffected == 0 {
		return
	}
	st := getState(cdb)
	entries := make([]*historylogModels.HistoryAction, 0, len(st.rows)+1)
	for _, r := range st.rows {
		entries = append(entries, l.entry(cdb, actionDelete, r, l.data(cdb.Statement.Schema, r), nil))
	}
	if len(entries) == 0 {
		entries = append(entries, l.summary(cdb, actionDelete))
	}
	l.write(cdb, entries)
}

// entry describes the change of one object.
func (l *recorder) entry(cdb *gorm.DB, action string, r row, data map[string]any, changes map[string]historylogModels.FieldChange) *historylogModels.HistoryAction {
	var (
		ctx       = cdb.Statement.Context
		user, acc = session.UserAccount(ctx)
		key       = r.key
	)
	if len(key) > maxKeyLength {
		key = strings.ToValidUTF8(key[:maxKeyLength], "")
	}
	act := &historylogModels.HistoryAction{
		ID:         uuid.New(),
		RequestID:  requestid.Get(ctx),
		Name:       gocast.Or(historylog.ActionFromContext(ctx), action),
		Message:    historylog.MessageFromContext(ctx),
		UserID:     idOf(user),
		AccountID:  idOf(acc),
		ObjectType: gocast.Or(cdb.Statement.Schema.Name, cdb.Statement.Table),
		ObjectID:   r.id,
		ObjectIDs:  key,
		Data:       gosql.NullableJSON[map[string]any]{Data: &data},
		ActionAt:   time.Now(),
	}
	if changes != nil {
		act.Changes = gosql.NullableJSON[map[string]historylogModels.FieldChange]{Data: &changes}
	}
	return act
}

// summary describes a statement whose rows are unknown or too many. The key
// from historylog.WithPK is used if there is one.
func (l *recorder) summary(cdb *gorm.DB, action string) *historylogModels.HistoryAction {
	var r row
	if pk := historylog.PKFromContext(cdb.Statement.Context); pk != nil && cdb.RowsAffected == 1 {
		r.key, r.id = keyString(pk), gocast.Uint64(pk)
	}
	data := map[string]any{"rows_affected": cdb.RowsAffected}
	if assigned := l.assigned(cdb.Statement); len(assigned) > 0 {
		data["assigned"] = assigned
	}
	return l.entry(cdb, action, r, data, nil)
}

// assigned returns the values that the statement sets.
func (l *recorder) assigned(stmt *gorm.Statement) map[string]any {
	values, ok := stmt.Dest.(map[string]any)
	if !ok {
		return nil
	}
	res := make(map[string]any, len(values))
	for name, value := range values {
		field := stmt.Schema.LookUpField(name)
		switch {
		case field == nil:
			// Not a column of the model: it can't be checked for a tag
		case field.Tag.Get("historylog") == tagExclude:
		case l.isSensitive(field):
			res[field.DBName] = historylogModels.FieldChange{Redacted: true}
		default:
			if expr, ok := value.(clause.Expr); ok {
				value = expr.SQL
			}
			res[field.DBName] = encode(value)
		}
	}
	return res
}

func (l *recorder) write(cdb *gorm.DB, entries []*historylogModels.HistoryAction) {
	if len(entries) == 0 || cdb.Error != nil {
		return
	}
	l.isolated(cdb, "write the entries", func(tx *gorm.DB) error {
		if !l.changesSupported(cdb, tx) {
			tx = tx.Omit(changesColumn).Session(&gorm.Session{})
		}
		for start := 0; start < len(entries); start += insertBatch {
			batch := entries[start:min(start+insertBatch, len(entries))]
			if err := tx.Create(&batch).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// isolated runs the queries of the history through the connection of the
// statement. In strict mode an error fails the statement. Otherwise it is only
// logged, and a savepoint keeps the transaction of the statement usable:
// Postgres aborts a transaction after any error.
func (l *recorder) isolated(cdb *gorm.DB, what string, fn func(tx *gorm.DB) error) {
	tx := cdb.Session(&gorm.Session{NewDB: true, SkipHooks: true})
	if l.strict {
		if err := fn(tx); err != nil {
			_ = cdb.AddError(fmt.Errorf("history log: %s: %w", what, err))
		}
		return
	}

	inTx := inTransaction(cdb)
	if inTx {
		if err := tx.SavePoint(savepointName).Error; err != nil {
			l.report(cdb, what, err)
			return
		}
	}
	if err := fn(tx); err != nil {
		l.report(cdb, what, err)
		if inTx {
			_ = tx.RollbackTo(savepointName).Error
		}
	}
	if inTx && supportsRelease(cdb) {
		_ = tx.Exec("RELEASE SAVEPOINT " + savepointName).Error
	}
}

func (l *recorder) report(cdb *gorm.DB, what string, err error) {
	ctxlogger.Get(cdb.Statement.Context).Error("history log",
		zap.String("step", what),
		zap.String("table", cdb.Statement.Table),
		zap.Error(err))
}

// modelKeys returns the primary keys set in the struct or in the slice.
func modelKeys(stmt *gorm.Statement, value reflect.Value) (keys [][]any) {
	eachStruct(value, func(rv reflect.Value) {
		if key, _, _ := primaryKey(stmt.Context, stmt.Schema, rv); key != nil {
			keys = append(keys, key)
		}
	})
	return keys
}

func (l *recorder) fetchByKeys(tx *gorm.DB, stmt *gorm.Statement, keys [][]any) ([]row, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	// Unscoped: an update may set the soft delete column
	return fetch(selectQuery(tx, stmt).Unscoped().Clauses(clause.Where{
		Exprs: []clause.Expression{keysCondition(stmt, keys)},
	}), stmt)
}

// keysCondition matches the rows by primary key. Composite keys are compared
// column by column: not every database supports (a, b) IN ((1, 2), ...).
func keysCondition(stmt *gorm.Statement, keys [][]any) clause.Expression {
	names := stmt.Schema.PrimaryFieldDBNames
	if len(names) == 1 {
		column, values := schema.ToQueryValues(stmt.Table, names, keys)
		return clause.IN{Column: column, Values: values}
	}
	rows := make([]clause.Expression, 0, len(keys))
	for _, key := range keys {
		parts := make([]clause.Expression, 0, len(names))
		for i, name := range names {
			parts = append(parts, clause.Eq{Column: clause.Column{Table: stmt.Table, Name: name}, Value: key[i]})
		}
		rows = append(rows, clause.And(parts...))
	}
	return clause.And(clause.Or(rows...))
}

func selectQuery(tx *gorm.DB, stmt *gorm.Statement) *gorm.DB {
	query := tx.Table(stmt.Table)
	if stmt.TableExpr != nil {
		query.Statement.TableExpr = stmt.TableExpr
	}
	if stmt.Unscoped {
		query = query.Unscoped()
	}
	return query
}

func fetch(query *gorm.DB, stmt *gorm.Statement) ([]row, error) {
	list := reflect.New(reflect.SliceOf(stmt.Schema.ModelType))
	if err := query.Find(list.Interface()).Error; err != nil {
		return nil, err
	}
	rows := make([]row, 0, list.Elem().Len())
	eachStruct(list.Elem(), func(rv reflect.Value) {
		rows = append(rows, snapshot(stmt.Context, stmt.Schema, rv))
	})
	return rows, nil
}

// eachStruct calls fn for the struct, or for every struct of the slice.
func eachStruct(rv reflect.Value, fn func(reflect.Value)) {
	switch rv = reflect.Indirect(rv); rv.Kind() {
	case reflect.Struct:
		fn(rv)
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			if item := reflect.Indirect(rv.Index(i)); item.Kind() == reflect.Struct {
				fn(item)
			}
		}
	}
}

func supportsRowLock(db *gorm.DB) bool {
	name := db.Name()
	return name == "postgres" || name == "mysql"
}

func supportsRelease(db *gorm.DB) bool {
	return supportsRowLock(db) || db.Name() == "sqlite"
}

func idOf(obj interface{ GetID() uint64 }) uint64 {
	if gocast.IsNil(obj) {
		return 0
	}
	return obj.GetID()
}
