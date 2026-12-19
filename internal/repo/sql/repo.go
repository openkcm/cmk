package sql

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/multitenancy"
	"github.com/openkcm/cmk/internal/repo"
	"github.com/openkcm/cmk/internal/repo/violations"
	cmkcontext "github.com/openkcm/cmk/utils/context"
)

const (
	pqUniqueViolationErrCode = "23505" // see https://www.postgresql.org/docs/14/errcodes-appendix.html
	PublicSchema             = "public"
)

type ctxKey string

const dbCtxKey ctxKey = "transactionRepo"

var (
	ErrUnsupportedOrderDirective = errors.New("unsupported order directive")
	ErrFilterValuesEmpty         = errors.New("filter must have a values field to populate")
)

// ResourceRepository represents the repository for managing Resource data.
type ResourceRepository struct {
	db *multitenancy.DB
}

// NewRepository creates and returns a new instance of ResourceRepository.
func NewRepository(db *multitenancy.DB) *ResourceRepository {
	return &ResourceRepository{
		db: db,
	}
}

// WithTenant runs GORM actions for a specific tenant
func (r *ResourceRepository) WithTenant(
	ctx context.Context,
	resource repo.Resource,
	fn func(tx *multitenancy.DB) error,
) error {
	var schemaName string

	if resource.IsSharedModel() {
		schemaName = PublicSchema
	} else {
		name, err := r.getSchemaFromCtx(ctx)
		if err != nil {
			return err
		}

		schemaName = name
	}

	var db *multitenancy.DB

	txDB, ok := ctx.Value(dbCtxKey).(*multitenancy.DB)
	if ok {
		db = txDB
	} else {
		db = r.db
	}

	// Inside a transaction, dont call WithTenant
	// so a new transaction is not started
	if txDB != nil && ok {
		db = db.WithContext(ctx)
		reset, err := db.UseTenant(ctx, schemaName)

		defer func() {
			if reset != nil {
				resetErr := reset()
				if resetErr != nil {
					log.Error(ctx, "error resetting tenant", resetErr)
				}
			}
		}()

		if err != nil {
			return errs.Wrap(repo.ErrWithTenant, err)
		}

		return fn(db)
	}

	var err error

	txErr := db.WithTenant(
		ctx, schemaName, func(tx *multitenancy.DB) error {
			err = fn(tx)
			return err
		},
	)
	if txErr != nil {
		return errs.Wrap(repo.ErrTransaction, err)
	}

	return err
}

// Create adds meta information and stores a Resource.
func (r *ResourceRepository) Create(ctx context.Context, resource repo.Resource) error {
	return r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			err := tx.WithContext(ctx).Create(resource).Error
			if err != nil {
				log.Error(ctx, "error creating resource", err)

				if errors.Is(err, gorm.ErrDuplicatedKey) || violations.IsUniqueConstraint(err) {
					return errs.Wrap(repo.ErrUniqueConstraint, err)
				}

				return errs.Wrap(repo.ErrCreateResource, err)
			}

			return nil
		},
	)
}

// Count returns the number of records matching the query conditions.
func (r *ResourceRepository) Count(
	ctx context.Context,
	resource repo.Resource,
	query repo.Query,
) (int, error) {
	var count int64

	err := r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			db := tx.Model(resource)

			db, err := applyQuery(db, resource, query)
			if err != nil {
				return err
			}

			db = applyLocking(db, query)

			res := db.Count(&count)
			if res.Error != nil {
				log.Error(ctx, "error counting resources", res.Error)
				return errs.Wrap(repo.ErrGetResource, res.Error)
			}

			return nil
		},
	)
	if err != nil {
		return 0, err
	}

	return int(count), nil
}

// OffboardTenant cleans up the database by dropping the tenant-specific schema and associated tables.
// This method is intended to be used after a tenant has been removed.
func (r *ResourceRepository) OffboardTenant(ctx context.Context, tenantID string) error {
	return r.db.OffboardTenant(ctx, tenantID)
}

// List retrieves records from the database based on the provided query parameters and model.
// Result is an address
func (r *ResourceRepository) List(
	ctx context.Context,
	resource repo.Resource,
	result any,
	query repo.Query,
) error {
	return r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			db, err := applyQuery(tx.Model(result), resource, query)
			if err != nil {
				return err
			}

			db, err = applyOrder(db, query)
			if err != nil {
				return err
			}

			res := applyPagination(db, query).Find(result)
			if res.Error != nil {
				return res.Error
			}

			return nil
		},
	)
}

// Delete removes the Resource.
//
// It returns true if a record was deleted successfully,
// false if there was no record to delete,
// and error if there was an error during the deletion.
// If no query is provided it deletes the item by the primaryKey
func (r *ResourceRepository) Delete(
	ctx context.Context,
	resource repo.Resource,
	query repo.Query,
) (bool, error) {
	var result *gorm.DB

	err := r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			db, err := applyQuery(
				tx.Clauses(clause.Returning{}),
				resource,
				query,
			)
			if err != nil {
				return err
			}

			result = applyPagination(db, query).Delete(resource)

			if result.Error != nil {
				log.Error(ctx, "error deleting resource", result.Error)
				return errs.Wrap(repo.ErrDeleteResource, result.Error)
			}

			return nil
		},
	)
	if err != nil {
		return false, err
	}

	return result.RowsAffected > 0, nil
}

// First fill given Resource with data, if found. Given Resource is used as query data.
// It will find the resource with the primary key as the where condition by omition
func (r *ResourceRepository) First(
	ctx context.Context,
	resource repo.Resource,
	query repo.Query,
) (bool, error) {
	var res *gorm.DB

	err := r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			db, err := applyQuery(tx.Model(resource), resource, query)
			if err != nil {
				return err
			}

			db, err = applyOrder(db, query)
			if err != nil {
				return err
			}

			db = applyPagination(db, query)
			db = applyLocking(db, query)

			res = db.First(resource)

			if res.Error != nil {
				log.Error(ctx, "error finding the resource", res.Error)

				if errors.Is(res.Error, gorm.ErrRecordNotFound) {
					return errs.Wrap(repo.ErrNotFound, res.Error)
				}

				return errs.Wrap(repo.ErrGetResource, res.Error)
			}

			return nil
		},
	)
	if err != nil {
		return false, err
	}

	return res.RowsAffected > 0, nil
}

// Patch will patch the resource with primary key as the where condition.
//
// It returns true if a record was patched successfully,
// and error if there was an error during the patch.
func (r *ResourceRepository) Patch(
	ctx context.Context,
	resource repo.Resource,
	query repo.Query,
) (bool, error) {
	var res *gorm.DB

	err := r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			res = tx.Model(resource)

			res = applyUpdateQuery(
				res.Clauses(clause.Returning{}),
				query,
			).Updates(resource)

			db, err := applyQuery(res, resource, query)
			if err != nil {
				return err
			}

			res = applyPagination(db, query)

			err = res.Error
			if err != nil {
				log.Error(ctx, "error updating resource", err)

				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errs.Wrap(repo.ErrNotFound, err)
				}

				if violations.IsUniqueConstraint(err) ||
					errors.Is(err, gorm.ErrDuplicatedKey) {
					return errs.Wrap(repo.ErrUniqueConstraint, err)
				}

				return err
			}

			return nil
		},
	)
	if err != nil {
		return false, errs.Wrap(repo.ErrUpdateResource, err)
	}

	return res.RowsAffected > 0, nil
}

// Set will create an item or update it if it already exists.
// Uses query.ConflictColumns to specify which columns determine a conflict (default: primary key).
// Uses query.UpdateFields.Fields to specify which columns to update on conflict (default: all).
func (r *ResourceRepository) Set(ctx context.Context, resource repo.Resource, query repo.Query) error {
	return r.WithTenant(
		ctx, resource, func(tx *multitenancy.DB) error {
			onConflict := clause.OnConflict{UpdateAll: true}

			if len(query.ConflictColumns) > 0 {
				columns := make([]clause.Column, len(query.ConflictColumns))
				for i, col := range query.ConflictColumns {
					columns[i] = clause.Column{Name: col}
				}

				onConflict = clause.OnConflict{
					Columns: columns,
				}

				if len(query.UpdateFields.Fields) > 0 {
					onConflict.DoUpdates = clause.AssignmentColumns(query.UpdateFields.Fields)
				} else {
					onConflict.UpdateAll = true
				}
			}

			err := tx.Clauses(onConflict).Create(resource).Error
			if err != nil {
				log.Error(ctx, "error setting the resource", err)
				return errs.Wrap(repo.ErrSetResource, err)
			}

			return nil
		},
	)
}

// GetFilterOptions populates the filters slice with the possible values for each column
func (r *ResourceRepository) GetFilterOptions(
	ctx context.Context,
	resource repo.Resource,
	filters []repo.Filter,
	query repo.Query,
) error {
	if len(filters) == 0 {
		return nil
	}

	return r.WithTenant(ctx, resource, func(tx *multitenancy.DB) error {
		parts := make([]any, 0, len(filters))
		placeholders := make([]string, 0, len(filters))
		columnMap := make(map[string]*[]string, len(filters))

		db, err := applyQuery(tx.DB, resource, query)
		if err != nil {
			return err
		}

		for i := range filters {
			if filters[i].Values == nil {
				return ErrFilterValuesEmpty
			}

			col := filters[i].Column
			columnMap[col] = filters[i].Values

			q := db.Session(&gorm.Session{}).
				Table(resource.TableName()).
				Select("? AS column_name, "+col+"::text AS value", col).
				Where(col + " IS NOT NULL").
				Distinct()

			parts = append(parts, q)
			placeholders = append(placeholders, "?")
		}

		unionSQL := strings.Join(placeholders, " UNION ")

		var results []struct {
			ColumnName string `gorm:"column:column_name"`
			Value      string `gorm:"column:value"`
		}

		if err := tx.Raw(unionSQL, parts...).Scan(&results).Error; err != nil {
			return errs.Wrap(repo.ErrGetResource, err)
		}

		for _, row := range results {
			if val, ok := columnMap[row.ColumnName]; ok {
				*val = append(*val, row.Value)
			}
		}

		return nil
	})
}

// Transaction wraps a function inside a database transaction.
// txFunc is a type TransactionFunc where we can define the transactional logic.
// if txFunc return no error then transaction is committed,
// else if txFunc return error then transaction is rolled back.
// Note: please dont use Goroutines inside the txFunc as this might lead to panic.
func (r *ResourceRepository) Transaction(ctx context.Context, txFunc repo.TransactionFunc) error {
	if _, ok := ctx.Value(dbCtxKey).(*multitenancy.DB); ok {
		return txFunc(ctx)
	}
	err := r.db.WithContext(ctx).Transaction(
		func(db *multitenancy.DB) error {
			ctx := context.WithValue(ctx, dbCtxKey, db)
			return txFunc(ctx)
		},
	)
	if err != nil {
		return errs.Wrap(repo.ErrTransaction, err)
	}

	return nil
}

func (r *ResourceRepository) getSchemaFromCtx(ctx context.Context) (string, error) {
	tenant, err := cmkcontext.ExtractTenantID(ctx)
	if err != nil {
		return "", errs.Wrap(repo.ErrWithTenant, err)
	}

	var existingTenant model.Tenant

	err = r.db.WithContext(ctx).Where(repo.IDField+" = ?", tenant).First(&existingTenant).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", repo.ErrTenantNotFound
	} else if err != nil {
		return "", errs.Wrap(repo.ErrWithTenant, err)
	}

	return existingTenant.SchemaName, nil
}

// apply locking on the db query
func applyLocking(db *gorm.DB, query repo.Query) *gorm.DB {
	switch query.Lock {
	case repo.LockForUpdate:
		return db.Clauses(clause.Locking{Strength: "UPDATE"})
	case repo.LockForUpdateSkipLocked:
		return db.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
	}
	return db
}

// apply update operations on the db action
//
//nolint:unqueryvet
func applyUpdateQuery(db *gorm.DB, query repo.Query) *gorm.DB {
	if query.UpdateFields.All {
		return db.Select("*")
	}

	if len(query.UpdateFields.Fields) > 0 {
		return db.Select(query.UpdateFields.Fields)
	}

	return db
}

// applyQuery applies the query to the database.
//
//nolint:cyclop
func applyQuery(db *gorm.DB, resource repo.Resource, query repo.Query) (*gorm.DB, error) {
	if len(query.SelectFields) > 0 {
		fields := make([]string, 0, len(query.SelectFields))

		for _, f := range query.SelectFields {
			fields = append(fields, f.SelectStatement())
		}

		s := strings.Join(fields, ",")
		db = db.Select(s)
	}

	if len(query.Group) > 0 {
		sel := strings.Join(query.Group, ",")
		db = db.Group(sel)
	}

	if len(query.Joins) > 0 {
		for _, join := range query.Joins {
			sql := join.JoinStatement()
			db = db.Joins(sql)
		}
	}

	if len(query.CompositeKeyGroup) > 0 {
		baseQuery := db.Session(&gorm.Session{NewDB: true})

		for i, ck := range query.CompositeKeyGroup {
			tk, err := handleCompositeKey(db, resource, ck.CompositeKey)
			if err != nil {
				return nil, err
			}

			if i == 0 {
				baseQuery = baseQuery.Where(tk)
				continue
			}

			if ck.IsStrict {
				baseQuery = baseQuery.Where(tk)
			} else {
				baseQuery = baseQuery.Or(tk)
			}
		}

		db = db.Where(baseQuery)
	}

	if len(query.PreloadModel) > 0 {
		for _, pr := range query.PreloadModel {
			db = db.Preload(pr)
		}
	}

	return db, nil
}

func applyPagination(db *gorm.DB, query repo.Query) *gorm.DB {
	if query.Limit <= 0 {
		query.Limit = repo.DefaultLimit
	}

	return db.Offset(query.Offset).Limit(query.Limit)
}

// handleCompositeKey applies the composite key to the query.
func handleCompositeKey(db *gorm.DB, resource repo.Resource, compositeKey repo.CompositeKey) (*gorm.DB, error) {
	tx := db.Session(&gorm.Session{NewDB: true})

	for _, cond := range compositeKey.Conds {
		// Table of field not set, by default use FROM table
		if !strings.Contains(cond.Field, ".") {
			// Quote in case table has reserved keyword
			// If it's public.Table, public quote should end before "."
			if !resource.IsSharedModel() {
				cond.Field = fmt.Sprintf(`"%s".%s`, resource.TableName(), cond.Field)
			} else {
				tableParts := strings.SplitN(resource.TableName(), ".", 2)
				cond.Field = fmt.Sprintf(`%s."%s".%s`, tableParts[0], tableParts[1], cond.Field)
			}
		}
		entry := cond.Value
		if entry.Err != nil {
			return nil, entry.Err
		}

		tx = applyFieldCondition(tx, cond.Field, entry.Key, compositeKey.IsStrict)
	}

	return tx, nil
}

func applyFieldCondition(tx *gorm.DB, field string, key repo.Key, isStrict bool) *gorm.DB {
	switch key.Operation {
	case repo.GreaterThan, repo.LessThan, repo.NotEqual, repo.ContainsOp, repo.GreaterThanOrEqual, repo.LessThanOrEqual:
		return applyCondition(tx, field, string(key.Operation), key.Value, isStrict)
	case repo.Equal:
		return applyFieldEqualCondition(tx, field, key, isStrict)
	}

	return nil
}

//nolint:cyclop
func applyFieldEqualCondition(tx *gorm.DB, field string, key repo.Key, isStrict bool) *gorm.DB {
	switch key.Value {
	case repo.Null:
		if isStrict {
			return tx.Where(field + " IS NULL")
		}
		return tx.Or(field + " IS NULL")
	case repo.NotNull:
		return tx.Where(field + " IS NOT NULL")
	case repo.NotEmpty:
		return tx.Where(field+" IS NOT NULL").Where(field+" != ?", "")
	case repo.Empty:
		return tx.Where(field+" IS NULL OR "+field+" = ?", "")
	case repo.FalseNull:
		return tx.Where(field+" IS NULL OR "+field+" = ?", false)
	default:
		v := reflect.ValueOf(key.Value)
		isSlice := (v.Kind() == reflect.Slice || v.Kind() == reflect.Array) && v.Type() != reflect.TypeFor[uuid.UUID]()

		if isSlice {
			return applyCondition(tx, field, "IN", key.Value, isStrict)
		}

		return applyCondition(tx, field, "=", key.Value, isStrict)
	}
}

func applyCondition(tx *gorm.DB, field, operator string, value any, isStrict bool) *gorm.DB {
	if isStrict {
		return tx.Where(fmt.Sprintf("%s %s ?", field, operator), value)
	}

	return tx.Or(fmt.Sprintf("%s %s ?", field, operator), value)
}

func applyOrder(db *gorm.DB, query repo.Query) (*gorm.DB, error) {
	if len(query.OrderExprs) == 0 {
		for _, order := range query.OrderFields {
			term, err := orderFieldTerm(order)
			if err != nil {
				return nil, err
			}

			db = db.Order(term)
		}

		return db, nil
	}

	// A clause.OrderBy expression and string .Order() calls clobber each other in
	// gorm, so all terms go into one expression.
	var (
		parts []string
		vars  []any
	)

	for _, expr := range query.OrderExprs {
		parts = append(parts, expr.SQL)
		vars = append(vars, expr.Vars...)
	}

	for _, order := range query.OrderFields {
		term, err := orderFieldTerm(order)
		if err != nil {
			return nil, err
		}

		parts = append(parts, term)
	}

	return db.Clauses(clause.OrderBy{
		Expression: clause.Expr{SQL: strings.Join(parts, ", "), Vars: vars},
	}), nil
}

func orderFieldTerm(order repo.OrderField) (string, error) {
	switch order.Direction {
	case repo.Desc:
		return order.Field + " desc", nil
	case repo.Asc:
		return order.Field + " asc", nil
	default:
		return "", ErrUnsupportedOrderDirective
	}
}
