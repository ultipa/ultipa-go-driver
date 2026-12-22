package types

import "strings"

// DBType distinguishes between node and edge operations.
type DBType int

const (
	DBTypeNode DBType = iota
	DBTypeEdge
)

// LabelInfo represents a label from SHOW LABELS.
//
// GQL supports multi-label nodes (e.g. (n:Person:Employee)), so the server
// returns labels as a list even when there is only one. Labels holds the raw
// list as returned by the server; single-label groups are length-1.
type LabelInfo struct {
	Labels []string // label names (multi-label aware)
	Type   string   // "NODE" or "EDGE"
}

// NodeTypeInfo represents a node type from SHOW NODE TYPES.
type NodeTypeInfo struct {
	Name       string
	Properties []PropertyDef
}

// EdgeTypeInfo represents an edge type from SHOW EDGE TYPES.
type EdgeTypeInfo struct {
	Name       string
	Properties []PropertyDef
}

// LabelDef defines a label with its properties, used when creating closed graphs.
type LabelDef struct {
	Name       string
	Properties []PropertyDef
}

// IndexProperty represents a property in an index definition.
type IndexProperty struct {
	Name         string
	PrefixLength int // 0 = no prefix, >0 = prefix length for STRING
}

// IndexInfo represents an index from SHOW INDEX.
type IndexInfo struct {
	IndexName    string
	EntityType   string // "NODE" or "EDGE"
	Label        string
	Property     string
	PrefixLength *int
	// PrefixLengths holds the raw prefix_length representation when present
	// (including composite strings such as "10, -"). Empty when NULL/absent.
	PrefixLengths string
	Status        string
	Progress      string
	IndexedCount  int64
	TotalCount    int64
	Error         string
}

// FulltextInfo represents a fulltext index from SHOW FULLTEXT.
type FulltextInfo struct {
	IndexName  string
	EntityType string // "NODE" or "EDGE"
	SchemaName string
	Properties string
	Analyzer   string
	Status     string
	DocCount   int64
	Progress   string
}

// TaskInfo represents a task from SHOW TASKS.
type TaskInfo struct {
	TaskId        string
	Type          string
	Query         string
	AlgoName      string
	Status        string
	StartedAt     string
	Progress      string
	Parameters    string
	NodesWritten  int64
	ComputeTimeMs int64
	WriteTimeMs   int64
}

// ProcessInfo represents a process from TOP.
type ProcessInfo struct {
	QueryId    string
	QueryText  string
	StartTime  string
	DurationMs int64
	Status     string
}

// GraphStats represents statistics from db.stats().
type GraphStats struct {
	GraphName         string
	NodeCount         int64
	EdgeCount         int64
	LabelCounts       map[string]int64
	EdgeLabelCounts   map[string]int64
	NodePropertyStats map[string]map[string]int64
	EdgePropertyStats map[string]map[string]int64
}

// InsertType controls the insert mode for GQL-based insert operations.
//
//   - InsertTypeNormal:    INSERT — error if `_id` already exists.
//   - InsertTypeOverwrite: INSERT OVERWRITE — REPLACE existing entity
//     wholesale on duplicate `_id`. Properties not in the write are LOST.
//   - InsertTypeUpsert:    UPSERT — MERGE new properties into existing
//     entity on duplicate `_id`. Properties not in the write are
//     PRESERVED; properties in the write OVERWRITE existing values.
//     Falls back to plain insert when no `_id` matches.
//
// Overwrite and Upsert are different semantics. Choose Upsert (merge)
// for partial-update workloads where you don't want to lose existing
// fields; choose Overwrite (replace) for known-clean re-ingest of an
// entity's full state.
type InsertType int

const (
	InsertTypeNormal    InsertType = 0
	InsertTypeOverwrite InsertType = 1
	InsertTypeUpsert    InsertType = 2
)

// InsertResponse represents the response for GQL-based insert operations.
type InsertResponse struct {
	RowsAffected int64
}

// AlgoInfo represents an algorithm from SHOW ALGOS.
type AlgoInfo struct {
	Name        string
	Category    string
	Description string
	Version     string
	Modes       []string
	Parameters  string
}

// AiStage represents a single streaming stage row returned by
// CALL ai.read(...) or CALL ai.gql(...). Known stage values are:
// start / routing / intent_extraction / describe_algorithm /
// generation / validation / execution / final / error.
type AiStage struct {
	Stage        string      // stage name (see above)
	Detail       string      // human-readable detail for the stage
	ElapsedMs    int64       // elapsed milliseconds at this stage
	TokensInput  int64       // input tokens consumed at this stage
	TokensOutput int64       // output tokens produced at this stage
	TokensCached int64       // cached tokens reused at this stage
	Data         interface{} // stage-specific payload (typically map[string]interface{})
}

// ParsePropertyTypeString converts a GQL type name string (e.g. "INTEGER",
// "STRING", "DECIMAL(10,2)", "VECTOR(128)", "LIST<INT64>") to a PropertyType.
// Returns PropertyTypeString for unrecognized types.
func ParsePropertyTypeString(s string) PropertyType {
	norm := strings.ToUpper(strings.TrimSpace(s))
	// Strip type parameters such as DECIMAL(10,2), VECTOR(128), LIST<INT64>, MAP<STRING, INT64>.
	if idx := strings.IndexAny(norm, "(<"); idx >= 0 {
		norm = strings.TrimSpace(norm[:idx])
	}
	// Strip trailing constraints if a caller passed a full type+constraint phrase.
	norm = stripTypeConstraints(norm)
	norm = strings.Join(strings.Fields(norm), "_")
	switch norm {
	case "INT32":
		return PropertyTypeInt32
	case "UINT32":
		return PropertyTypeUint32
	case "INT64", "INTEGER", "INT":
		return PropertyTypeInt64
	case "UINT64":
		return PropertyTypeUint64
	case "FLOAT", "FLOAT32":
		return PropertyTypeFloat
	case "DOUBLE", "FLOAT64":
		return PropertyTypeDouble
	case "STRING", "VARCHAR":
		return PropertyTypeString
	case "DATETIME":
		return PropertyTypeDatetime
	case "TIMESTAMP":
		return PropertyTypeTimestamp
	case "TEXT":
		return PropertyTypeText
	case "BLOB", "BYTES":
		return PropertyTypeBlob
	case "POINT":
		return PropertyTypePoint
	case "DECIMAL":
		return PropertyTypeDecimal
	case "LIST":
		return PropertyTypeList
	case "SET":
		return PropertyTypeSet
	case "MAP":
		return PropertyTypeMap
	case "NULL":
		return PropertyTypeNull
	case "BOOL", "BOOLEAN":
		return PropertyTypeBool
	case "LOCAL_DATETIME":
		return PropertyTypeLocalDatetime
	case "ZONED_DATETIME":
		return PropertyTypeZonedDatetime
	case "DATE":
		return PropertyTypeDate
	case "ZONED_TIME":
		return PropertyTypeZonedTime
	case "LOCAL_TIME":
		return PropertyTypeLocalTime
	case "YEAR_TO_MONTH":
		return PropertyTypeYearToMonth
	case "DAY_TO_SECOND":
		return PropertyTypeDayToSecond
	case "POINT3D":
		return PropertyTypePoint3D
	case "VECTOR":
		return PropertyTypeVector
	default:
		return PropertyTypeString
	}
}

// stripTypeConstraints removes trailing DDL constraint keywords (NOT NULL,
// NULL, UNIQUE, DEFAULT ..., PRIMARY KEY) from an uppercase type clause.
func stripTypeConstraints(upper string) string {
	fields := strings.Fields(upper)
	for i, f := range fields {
		switch f {
		case "NOT", "UNIQUE", "DEFAULT", "PRIMARY", "CHECK":
			return strings.Join(fields[:i], " ")
		case "NULL":
			if i > 0 {
				return strings.Join(fields[:i], " ")
			}
		}
	}
	return upper
}

// PropertyTypeToGQL converts a PropertyType to its GQL type name string.
func PropertyTypeToGQL(pt PropertyType) string {
	switch pt {
	case PropertyTypeInt32:
		return "INT32"
	case PropertyTypeUint32:
		return "UINT32"
	case PropertyTypeInt64:
		return "INT64"
	case PropertyTypeUint64:
		return "UINT64"
	case PropertyTypeFloat:
		return "FLOAT"
	case PropertyTypeDouble:
		return "DOUBLE"
	case PropertyTypeString:
		return "STRING"
	case PropertyTypeDatetime:
		return "DATETIME"
	case PropertyTypeTimestamp:
		return "TIMESTAMP"
	case PropertyTypeText:
		return "TEXT"
	case PropertyTypeBlob:
		return "BLOB"
	case PropertyTypePoint:
		return "POINT"
	case PropertyTypeDecimal:
		return "DECIMAL"
	case PropertyTypeList:
		return "LIST"
	case PropertyTypeSet:
		return "SET"
	case PropertyTypeMap:
		return "MAP"
	case PropertyTypeBool:
		return "BOOL"
	case PropertyTypeLocalDatetime:
		return "LOCAL_DATETIME"
	case PropertyTypeZonedDatetime:
		return "ZONED_DATETIME"
	case PropertyTypeDate:
		return "DATE"
	case PropertyTypeZonedTime:
		return "ZONED_TIME"
	case PropertyTypeLocalTime:
		return "LOCAL_TIME"
	case PropertyTypeYearToMonth:
		return "YEAR_TO_MONTH"
	case PropertyTypeDayToSecond:
		return "DAY_TO_SECOND"
	case PropertyTypePoint3D:
		return "POINT3D"
	case PropertyTypeVector:
		return "VECTOR"
	default:
		return "STRING"
	}
}

// splitTopLevelCommas splits s on commas that are not nested inside (...),
// <...>, [...], single quotes, or backticks.
func splitTopLevelCommas(s string) []string {
	var parts []string
	parenDepth := 0
	angleDepth := 0
	bracketDepth := 0
	var quote byte
	escaped := false
	start := 0

	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case '<':
			angleDepth++
		case '>':
			if angleDepth > 0 {
				angleDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ',':
			if parenDepth == 0 && angleDepth == 0 && bracketDepth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

// splitPropertyNameAndType separates the leading property name (bare or
// backtick-quoted) from the remaining type+constraints expression.
func splitPropertyNameAndType(part string) (name, rest string, ok bool) {
	part = strings.TrimSpace(part)
	if part == "" {
		return "", "", false
	}
	if part[0] == '`' {
		// Find matching unescaped closing backtick.
		var sb strings.Builder
		escaped := false
		for i := 1; i < len(part); i++ {
			c := part[i]
			if escaped {
				sb.WriteByte(c)
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '`' {
				rest = strings.TrimSpace(part[i+1:])
				if rest == "" {
					return "", "", false
				}
				return sb.String(), rest, true
			}
			sb.WriteByte(c)
		}
		return "", "", false
	}
	// Bare identifier: split on first whitespace.
	idx := strings.IndexAny(part, " \t\r\n")
	if idx < 0 {
		return "", "", false
	}
	name = part[:idx]
	rest = strings.TrimSpace(part[idx+1:])
	if name == "" || rest == "" {
		return "", "", false
	}
	return name, rest, true
}

// ParsePropertyString parses a comma-separated property definition string like
// "age INTEGER, name STRING, price DECIMAL(10,2) NOT NULL, vec VECTOR(128)"
// into a slice of PropertyDef.
func ParsePropertyString(s string) []PropertyDef {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}

	parts := splitTopLevelCommas(s)
	result := make([]PropertyDef, 0, len(parts))
	for _, part := range parts {
		name, typeExpr, ok := splitPropertyNameAndType(part)
		if !ok {
			continue
		}
		result = append(result, PropertyDef{
			Name: name,
			Type: ParsePropertyTypeString(typeExpr),
		})
	}
	return result
}
