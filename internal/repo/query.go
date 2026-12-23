package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/openkcm/cmk/internal/authz"
	"github.com/openkcm/cmk/internal/errs"
)

var ErrMultipleOperationsProvided = errors.New("multiple operations provided")

type (
	ComparisonOp   string
	OrderDirection string
)

const (
	Equal              ComparisonOp = "="
	NotEqual           ComparisonOp = "!="
	GreaterThan        ComparisonOp = ">"
	LessThan           ComparisonOp = "<"
	GreaterThanOrEqual ComparisonOp = ">="
	LessThanOrEqual    ComparisonOp = "<="
	ContainsOp         ComparisonOp = "ILIKE"

	Desc OrderDirection = "desc"
	Asc  OrderDirection = "asc"

	IDField             QueryField = "id"
	KeyIDField          QueryField = "key_id"
	ReplicaKeyIDField   QueryField = "replica_key_id"
	TypeField           QueryField = "type"
	RegionField         QueryField = "region"
	IdentifierField     QueryField = "identifier"
	KeyField            QueryField = "key"
	KeyTypeField        QueryField = "key_type"
	KeyConfigIDField    QueryField = "key_configuration_id"
	AdminGroupIDField   QueryField = "admin_group_id"
	ResourceIDField     QueryField = "resource_id"
	IsPrimaryField      QueryField = "is_primary"
	VersionField        QueryField = "version"
	NativeIDField       QueryField = "native_id"
	StateField          QueryField = "state"
	WorkflowStateField  QueryField = "workflow_state"
	StatusField         QueryField = "status"
	ArtifactField       QueryField = "artifact"
	UserField           QueryField = "user"
	ParametersField     QueryField = "parameters"
	WorkflowField       QueryField = "workflow"
	WorkflowIDField     QueryField = "workflow_id"
	GroupIDField        QueryField = "group_id"
	ApprovedField       QueryField = "approved"
	AssigneeRoleField   QueryField = "assignee_role"
	ArtifactTypeField   QueryField = "artifact_type"
	ArtifactIDField     QueryField = "artifact_id"
	ActionTypeField     QueryField = "action_type"
	InitiatorIDField    QueryField = "initiator_id"
	UserIDField         QueryField = "user_id"
	PrimaryKeyIDField   QueryField = "primary_key_id"
	CreatorIDField      QueryField = "creator_id"
	PurposeField        QueryField = "purpose"
	NameField           QueryField = "name"
	ErrorMessageField   QueryField = "error_message"
	ErrorCodeField      QueryField = "error_code"
	AutoRotateField     QueryField = "auto_rotate"
	ExpirationDateField QueryField = "expiration_date"
	CreationDateField   QueryField = "creation_date"
	CreatedField        QueryField = "created_at"
	UpdatedField        QueryField = "updated_at"
	RotatedField        QueryField = "rotated_at"
	IssuerURLField      QueryField = "issuer_url"
	IAMIdField          QueryField = "iam_identifier"
	UnderWorkflowField  QueryField = "under_workflow"
	DataField           QueryField = "data"
	Name                QueryField = "name"
	SystemGroupID       QueryField = "system_group_id"

	DescriptionField     QueryField = "description"
	SuppressWarningField QueryField = "suppress_warning"

	ArtifactNameField      QueryField = "artifact_name"
	ParamResourceNameField QueryField = "parameters_resource_name"

	// KeyconfigTotalSystems and KeyconfigTotalKeys are used as aliases in JOIN operations,
	// typically in combination with the tableName to reference aggregated fields.
	KeyconfigTotalSystems QueryField = "total_systems"
	KeyconfigTotalKeys    QueryField = "total_keys"

	// KeyconfigSystemsConnected and related constants are used as aliases for extended metadata aggregation.
	KeyconfigSystemsConnected  QueryField = "systems_connected"
	KeyconfigSystemsFailed     QueryField = "systems_failed"
	KeyconfigSystemsProcessing QueryField = "systems_processing"
	KeyconfigSystemsConnecting QueryField = "systems_connecting"

	// KeyconfigPendingApprovals is the alias for the pending approvals correlated subquery.
	KeyconfigPendingApprovals QueryField = "pending_approvals"
	SystemKeyconfigName       QueryField = "key_configuration_name"
	SystemTargetKeyconfigName QueryField = "target_key_configuration_name"
	TargetKeyConfigIDField    QueryField = "target_key_configuration_id"

	Null      QueryFieldValue = "null"
	NotNull   QueryFieldValue = "not_null"
	NotEmpty  QueryFieldValue = "not_empty"
	Empty     QueryFieldValue = "empty"
	FalseNull QueryFieldValue = "false_null"

	InnerJoin JoinType = "INNER"
	LeftJoin  JoinType = "LEFT"
	RightJoin JoinType = "RIGHT"
	FullJoin  JoinType = "FULL"

	// AllFunc is used to select all fields in a table, such as table.*.
	// For a simple * selection, do not provide any query function.
	AllFunc AggregateFunction = "*"

	MinFunc   AggregateFunction = "MIN"
	MaxFunc   AggregateFunction = "MAX"
	CountFunc AggregateFunction = "COUNT"
	SumFunc   AggregateFunction = "SUM"
	AvgFunc   AggregateFunction = "AVG"
)

// LockMode defines the row-level locking mode for SELECT queries in a database transaction.
type LockMode string

const (
	// LockForUpdate locks selected rows for update, blocking concurrent transactions.
	LockForUpdate LockMode = "FOR UPDATE"
	// LockForUpdateSkipLocked skips rows already locked by another transaction.
	LockForUpdateSkipLocked LockMode = "FOR UPDATE SKIP LOCKED"
)

type QueryFilter interface {
	QueryGetter
	GetFieldValues(field string) ([]any, error)
}

type QueryGetter interface {
	GetQuery() (*Query, error)
}

type Params interface {
	GetPagination() Pagination
	GetFilter() (QueryFilter, error)
	GetSearch() (QueryGetter, error)
}

type OrderGetter interface {
	GetOrder() (*Query, []OrderField, error)
}

// GetFilterFieldValues returns the values for the given field from the filter,
// type-asserted to T.
func GetFilterFieldValues[T any](f QueryFilter, field string) ([]T, error) {
	raw, err := f.GetFieldValues(field)
	if err != nil {
		return nil, errs.Wrap(ErrFieldValueTypeMismatch, err)
	}

	out := make([]T, 0, len(raw))

	for _, v := range raw {
		tv, ok := v.(T)
		if !ok {
			return nil, ErrFieldValueTypeMismatch
		}

		out = append(out, tv)
	}

	return out, nil
}

type Key struct {
	Value     any
	Operation ComparisonOp
}

// CompositeKeyEntry represents an entry in a CompositeKey,
// containing a Key and an optional error for validation or processing.
type CompositeKeyEntry struct {
	Key Key
	Err error
}

// CompositeKey is a collection of QueryField and matching value that are collectively used to find a record.
// IsStrict: False Conds: Key = 1, Key2 = 1  where Key = 1 OR Key2 = 1
type CompositeKey struct {
	IsStrict bool // IsStrict indicates if the composite key will use AND logic / OR logic for conditions.
	Conds    []Condition
}

type Condition struct {
	Field QueryField
	Value CompositeKeyEntry
}

func (c *Condition) String() string {
	return fmt.Sprintf("%s %s '%v'", c.Field, c.Value.Key.Operation, c.Value.Key.Value)
}

// NewCompositeKey creates and returns a new CompositeKey.
func NewCompositeKey() CompositeKey {
	return CompositeKey{
		IsStrict: true,
		Conds:    []Condition{},
	}
}

// Where adds a condition to the CompositeKey.
func (c CompositeKey) Where(q QueryField, v any,
	options ...func(v any) Key,
) CompositeKey {
	switch {
	case len(options) == 0:
		c.Conds = append(c.Conds,
			Condition{Field: q, Value: CompositeKeyEntry{Key: Key{Value: v, Operation: Equal}}})
	case len(options) > 1:
		c.Conds = append(c.Conds,
			Condition{Field: q, Value: CompositeKeyEntry{Err: ErrMultipleOperationsProvided}})
	default:
		c.Conds = append(c.Conds,
			Condition{Field: q, Value: CompositeKeyEntry{Key: options[0](v)}})
	}

	return c
}

func Contains(v any) Key {
	return Key{Value: v, Operation: ContainsOp}
}

func NotEq(v any) Key {
	return Key{Value: v, Operation: NotEqual}
}

func Gt(v any) Key {
	return Key{Value: v, Operation: GreaterThan}
}

func Gte(v any) Key {
	return Key{Value: v, Operation: GreaterThanOrEqual}
}

func Lt(v any) Key {
	return Key{Value: v, Operation: LessThan}
}

// JSONBField is used to point to a key in a jsonb
func JSONBField(column QueryField, key string) QueryField {
	return fmt.Sprintf("%s->>'%s'", column, key)
}

type Query struct {
	// Limit is a max size of returned elements.
	Limit int

	Offset int

	// Lock specifies the row-level locking mode for SELECT queries.
	// Rows locked by another transaction are skipped rather than waited on.
	// Must be used inside a transaction to be effective.
	Lock LockMode

	// CompositeKeys form the where part of the Query
	CompositeKeyGroup []CompositeKeyGroup

	// PreloadModel specifies which associations to preload.
	PreloadModel Preload

	// Used when updating a model with zero-values
	// If All is true all fields will be updated. Otherwise only the provided will be updated
	// If this is not provided, only non-zero values are updated
	UpdateFields Update

	// ConflictColumns specifies which columns define the upsert conflict for Set.
	// When empty, Set defaults to conflict on the primary key with update all.
	ConflictColumns []QueryField

	// Used whenever a custom select is desired
	// By default, if this is not provided select all fields
	SelectFields []*SelectField

	Joins    []JoinClause
	joinsSet map[string]bool

	// Used to aggregate columns. Use on GroupBy
	Group []QueryField

	OrderFields []OrderField

	OrderExprs []OrderExpr
}

type JoinType string

// JoinOnFilter is an extra constant predicate appended to a join's ON clause,
// e.g. AND "alias".key = 'externalName'.
type JoinOnFilter struct {
	Field string
	Value string
}

type JoinCondition struct {
	Table     table
	Field     string
	JoinTable table
	JoinField string
	Alias     string
	OnFilters []JoinOnFilter
}

// LateralJoin represents a LEFT JOIN LATERAL subquery that
// counts related records in another table, filtered by specific states.
type LateralJoin struct {
	Alias       string
	SelectField QueryField // COUNT(*) alias inside the subquery
	FromTable   table
	JoinTable   table
	JoinField   QueryField
	FilterField QueryField
	FilterTable table
	StateField  QueryField // column on JoinTable to filter by state
	States      []string   // allowed values for StateField
}

func (l *LateralJoin) statement() string {
	quoted := make([]string, len(l.States))
	for i, s := range l.States {
		quoted[i] = fmt.Sprintf("'%s'", s)
	}
	return fmt.Sprintf(
		`LEFT JOIN LATERAL (`+
			`SELECT COUNT(*) AS %s`+
			` FROM "%s" lf JOIN "%s" lj ON lf.%s = lj.%s`+
			` WHERE lf.%s = "%s".%s AND lj.%s IN (%s)`+
			`) %s ON true`,
		l.SelectField,
		l.FromTable.TableName(), l.JoinTable.TableName(),
		l.JoinField, IDField,
		l.FilterField, l.FilterTable.TableName(), IDField,
		l.StateField, strings.Join(quoted, ", "),
		l.Alias,
	)
}

// JoinClause holds either a regular OnCondition or a LateralJoin — never both.
// Construct via Query.Join() or Query.LateralJoin() rather than directly.
type JoinClause struct {
	Type        JoinType
	OnCondition *JoinCondition
	Lateral     *LateralJoin
}

func (r *JoinClause) JoinStatement() string {
	if r.Lateral != nil {
		return r.Lateral.statement()
	}

	joinTableName := r.OnCondition.JoinTable.TableName()
	joinTableRef := fmt.Sprintf(`"%s"`, joinTableName)

	// If alias is provided, use "table_name" AS "alias"
	if r.OnCondition.Alias != "" {
		joinTableRef = fmt.Sprintf(`"%s" AS "%s"`, joinTableName, r.OnCondition.Alias)
		joinTableName = r.OnCondition.Alias
	}

	statement := fmt.Sprintf(`%s JOIN %s ON "%s".%s = "%s".%s`,
		r.Type,
		joinTableRef,
		r.OnCondition.Table.TableName(),
		r.OnCondition.Field,
		joinTableName,
		r.OnCondition.JoinField)

	var joinConditions strings.Builder
	for _, f := range r.OnCondition.OnFilters {
		fmt.Fprintf(&joinConditions, ` AND "%s".%s = '%s'`, joinTableName, f.Field, f.Value)
	}
	statement += joinConditions.String()

	return statement
}

type Preload []string

type CaseWhenClause struct {
	Table     string
	Field     QueryField // WHEN field to compare
	Value     string     // literal value to compare against
	ThenField QueryField // THEN field to return if the WHEN condition is true
}

func (c CaseWhenClause) expr() string {
	return fmt.Sprintf(`CASE WHEN "%s".%s = '%s' THEN "%s".%s END`,
		c.Table, c.Field, c.Value, c.Table, c.ThenField)
}

func WithCaseWhen(c CaseWhenClause) func(*SelectField) {
	return func(f *SelectField) { f.CaseWhen = &c }
}

type SelectField struct {
	Field    QueryField
	Func     QueryFunction
	Alias    string
	CaseWhen *CaseWhenClause
}

func NewSelectField(field QueryField, f QueryFunction, opts ...func(*SelectField)) *SelectField {
	sf := &SelectField{
		Field: field,
		Func:  f,
	}
	for _, o := range opts {
		o(sf)
	}
	return sf
}

func NewConditionalSelectField(alias string, ck ...CompositeKeyGroup) *SelectField {
	var fieldBuilder strings.Builder

	for i, k := range ck {
		if i != 0 {
			fmt.Fprintf(&fieldBuilder, " %v ", isStrictToString(k.IsStrict))
		}

		fmt.Fprintf(&fieldBuilder, "(%s)", k.String())
	}

	field := fmt.Sprintf("(%s)", fieldBuilder.String())

	return &SelectField{
		Field: field,
		Alias: alias,
	}
}

func (f *SelectField) SelectStatement() string {
	field := f.Field
	if f.CaseWhen != nil {
		field = f.CaseWhen.expr()
	}
	switch f.Func.Function {
	case AllFunc:
		field += ".*"
	case MaxFunc, MinFunc, AvgFunc, CountFunc, SumFunc:
		if f.Func.Distinct {
			field = fmt.Sprintf("%s(DISTINCT %s)", f.Func.Function, field)
		} else {
			field = fmt.Sprintf("%s(%s)", f.Func.Function, field)
		}
	}

	if f.Alias != "" {
		field = fmt.Sprintf("%s as %s", field, f.Alias)
	}

	return field
}

type Update struct {
	Fields []QueryField
	All    bool
}

type QueryField = string

type AggregateFunction string

type QueryFunction struct {
	Function AggregateFunction
	Distinct bool
}

type QueryFieldValue = string

type OrderField struct {
	Field     QueryField
	Direction OrderDirection
}

type OrderExpr struct {
	SQL  string
	Vars []any
}

// Filter maps a struct field to a DB column for GetFilterOptions
type Filter struct {
	Values *[]string
	Column string
}

// NewQuery creates and returns a new empty query.
func NewQuery() *Query {
	return &Query{
		CompositeKeyGroup: make([]CompositeKeyGroup, 0),
		Joins:             make([]JoinClause, 0),
		joinsSet:          make(map[string]bool),
		UpdateFields: Update{
			Fields: make([]QueryField, 0),
			All:    false,
		},
		SelectFields: make([]*SelectField, 0),
	}
}

type LoadingFields struct {
	Table       table
	JoinField   QueryField
	SelectField SelectField
}

func NewQueryWithFieldLoading(table table, fields ...LoadingFields) *Query {
	query := NewQuery()

	selectFields := make([]*SelectField, 0, len(fields))
	for _, f := range fields {
		selectField := NewSelectField(fmt.Sprintf("%s.%s", f.Table.TableName(), f.SelectField.Field), f.SelectField.Func)
		if f.SelectField.Alias != "" {
			selectField.SetAlias(f.SelectField.Alias)
		}

		selectFields = append(selectFields, selectField)
	}

	query = query.Select(
		append(
			[]*SelectField{
				NewSelectField(table.TableName(), QueryFunction{Function: AllFunc}),
			}, selectFields...,
		)...,
	)

	for _, f := range fields {
		// It's an aggregate on the same table
		if f.Table == table {
			continue
		}

		joinCond := JoinCondition{
			Table:     table,
			Field:     IDField,
			JoinTable: f.Table,
			JoinField: f.JoinField,
		}

		query = query.Join(LeftJoin, joinCond)
	}

	// There are fields outside of the selected table
	if len(query.Joins) > 0 {
		query = query.GroupBy(fmt.Sprintf("%s.%s", table.TableName(), IDField))
	}

	return query
}

func (f *SelectField) SetAlias(alias string) *SelectField {
	f.Alias = alias
	return f
}

type CompositeKeyGroup struct {
	CompositeKey CompositeKey
	IsStrict     bool
}

func isStrictToString(b bool) string {
	if b {
		return "AND"
	}

	return "OR"
}

func NewCompositeKeyGroup(key CompositeKey) CompositeKeyGroup {
	return CompositeKeyGroup{
		CompositeKey: key,
		IsStrict:     true,
	}
}

func (ckg *CompositeKeyGroup) String() string {
	var strBuilder strings.Builder

	for i, ck := range ckg.CompositeKey.Conds {
		if i != 0 {
			fmt.Fprintf(&strBuilder, " %s ", isStrictToString(ckg.CompositeKey.IsStrict))
		}

		strBuilder.WriteString(ck.String())
	}

	str := strBuilder.String()

	return str
}

func (q *Query) Where(conds ...CompositeKeyGroup) *Query {
	q.CompositeKeyGroup = append(q.CompositeKeyGroup, conds...)
	return q
}

func (q *Query) Merge(other *Query) *Query {
	if other == nil {
		return q
	}

	q.Where(other.CompositeKeyGroup...)
	for _, j := range other.Joins {
		if j.OnCondition != nil {
			q.Join(j.Type, *j.OnCondition)
		} else if j.Lateral != nil {
			q.LateralJoin(*j.Lateral)
		}
	}

	return q
}

func (q *Query) Preload(model Preload) *Query {
	q.PreloadModel = append(q.PreloadModel, model...)
	return q
}

func (q *Query) GroupBy(field ...QueryField) *Query {
	q.Group = append(q.Group, field...)
	return q
}

func (q *Query) UpdateAll(b bool) *Query {
	q.UpdateFields.All = b
	return q
}

func (q *Query) Update(fields ...QueryField) *Query {
	q.UpdateFields.Fields = append(q.UpdateFields.Fields, fields...)
	return q
}

func (q *Query) OnConflict(columns ...QueryField) *Query {
	q.ConflictColumns = columns
	return q
}

func (q *Query) Select(fields ...*SelectField) *Query {
	q.SelectFields = append(q.SelectFields, fields...)
	return q
}

// SetLimit sets the limit value for the query.
func (q *Query) SetLimit(limit int) *Query {
	q.Limit = limit
	return q
}

// SetOffset sets the offset value for the query.
func (q *Query) SetOffset(offset int) *Query {
	q.Offset = offset
	return q
}

type table interface {
	TableName() string
	TableResourceType() authz.RepoResourceType
	CheckAuthz(ctx context.Context,
		authzHandler *authz.Handler[authz.RepoResourceType, authz.RepoAction],
		action authz.RepoAction) (bool, error)
}

func (q *Query) Join(joinType JoinType, onCondition JoinCondition) *Query {
	joinClause := JoinClause{
		Type:        joinType,
		OnCondition: &onCondition,
	}
	joinKey := joinClause.JoinStatement()

	if !q.joinsSet[joinKey] {
		q.Joins = append(q.Joins, joinClause)
		q.joinsSet[joinKey] = true
	}

	return q
}

func (q *Query) LateralJoin(l LateralJoin) *Query {
	joinKey := "lateral:" + l.Alias

	if !q.joinsSet[joinKey] {
		q.Joins = append(q.Joins, JoinClause{Lateral: &l})
		q.joinsSet[joinKey] = true
	}

	return q
}

func (q *Query) Order(orderFields ...OrderField) *Query {
	q.OrderFields = append(q.OrderFields, orderFields...)
	return q
}

func (q *Query) OrderByExpr(exprs ...OrderExpr) *Query {
	q.OrderExprs = append(q.OrderExprs, exprs...)
	return q
}

// WithLock sets the row-level locking mode for the query.
// Must be called within a transaction to have effect.
func (q *Query) WithLock(mode LockMode) *Query {
	q.Lock = mode
	return q
}
