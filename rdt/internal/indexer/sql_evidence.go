package indexer

import (
	"strings"

	"github.com/dlclark/regexp2"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

const SQLEvidenceVersion = "postgresql-ast-18.1.5-v1"

var literalResourceRe = regexp2.MustCompile(`\.(from|rpc|collection)\s*\(\s*(['"])([A-Za-z_][A-Za-z0-9_.]{0,127})\2\s*(?=[,)])`, regexp2.None)

type SQLRelation struct {
	Schema *string `json:"schema"`
	Name   string  `json:"name"`
}

type SQLDeclaration struct {
	Kind          string       `json:"kind"`
	Path          string       `json:"path,omitempty"`
	Relation      *SQLRelation `json:"relation,omitempty"`
	Name          string       `json:"name,omitempty"`
	Command       string       `json:"command,omitempty"`
	Permissive    *bool        `json:"permissive,omitempty"`
	Roles         []string     `json:"roles,omitempty"`
	Operation     string       `json:"operation,omitempty"`
	QualifiedName []string     `json:"qualifiedName,omitempty"`
	ByteStart     int          `json:"byteStart"`
	ByteEnd       int          `json:"byteEnd"`
	Excerpt       string       `json:"excerpt,omitempty"`
	Completeness  string       `json:"completeness"`
}

type SQLEvidenceResult struct {
	Version      string           `json:"version"`
	State        string           `json:"state"`
	Declarations []SQLDeclaration `json:"declarations"`
	Scope        string           `json:"scope"`
}

type LiteralResource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type AuthInventoryEntry struct {
	Resource           string           `json:"resource"`
	Declarations       []SQLDeclaration `json:"declarations"`
	RuntimeEnforcement string           `json:"runtimeEnforcement"`
	Interpretation     string           `json:"interpretation"`
}

type SQLRowInput struct {
	Path        string             `json:"path"`
	SQLEvidence *SQLEvidenceResult `json:"sqlEvidence,omitempty"`
}

type BodyHolder struct {
	Body string
}

func makeRelation(rv *pg_query.RangeVar) *SQLRelation {
	if rv == nil {
		return nil
	}
	var schema *string
	if rv.Schemaname != "" {
		s := rv.Schemaname
		schema = &s
	}
	return &SQLRelation{Schema: schema, Name: rv.Relname}
}

func extractNodeNames(nodes []*pg_query.Node) []string {
	out := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n == nil {
			continue
		}
		if s := n.GetString_(); s != nil && s.Sval != "" {
			out = append(out, s.Sval)
		}
	}
	return out
}

func ParseSQLEvidence(source string) SQLEvidenceResult {
	tree, err := pg_query.Parse(source)
	if err != nil {
		return SQLEvidenceResult{
			Version:      SQLEvidenceVersion,
			State:        "unavailable",
			Declarations: []SQLDeclaration{},
			Scope:        "SQL syntax/dialect could not be parsed. No policy ownership or authorization inference is permitted.",
		}
	}
	rawBytes := []byte(source)
	declarations := []SQLDeclaration{}

	for _, row := range tree.Stmts {
		if row == nil || row.Stmt == nil {
			continue
		}
		start := int(row.StmtLocation)
		if start < 0 {
			start = 0
		}
		if start > len(rawBytes) {
			start = len(rawBytes)
		}
		end := len(rawBytes)
		if row.StmtLen > 0 {
			end = start + int(row.StmtLen)
			if end > len(rawBytes) {
				end = len(rawBytes)
			}
		}
		statement := string(rawBytes[start:end])
		excerpt := statement
		completeness := "complete-statement"
		if len(statement) > 1800 {
			excerpt = statement[:1800]
			completeness = "prefix-only"
		}

		if policy := row.Stmt.GetCreatePolicyStmt(); policy != nil {
			perm := policy.Permissive
			roles := make([]string, 0, len(policy.Roles))
			for _, r := range policy.Roles {
				if rs := r.GetRoleSpec(); rs != nil {
					if rs.Rolename != "" {
						roles = append(roles, rs.Rolename)
					} else {
						roles = append(roles, rs.Roletype.String())
					}
				}
			}
			declarations = append(declarations, SQLDeclaration{
				Kind:         "policy",
				Relation:     makeRelation(policy.Table),
				Name:         policy.PolicyName,
				Command:      policy.CmdName,
				Permissive:   &perm,
				Roles:        roles,
				ByteStart:    start,
				ByteEnd:      end,
				Excerpt:      excerpt,
				Completeness: completeness,
			})
		}
		if alter := row.Stmt.GetAlterTableStmt(); alter != nil {
			for _, cmdNode := range alter.Cmds {
				cmd := cmdNode.GetAlterTableCmd()
				if cmd == nil {
					continue
				}
				op := cmd.Subtype.String()
				if op == "AT_EnableRowSecurity" || op == "AT_DisableRowSecurity" || op == "AT_ForceRowSecurity" || op == "AT_NoForceRowSecurity" {
					declarations = append(declarations, SQLDeclaration{
						Kind:         "row-security",
						Relation:     makeRelation(alter.Relation),
						Operation:    op,
						ByteStart:    start,
						ByteEnd:      end,
						Excerpt:      excerpt,
						Completeness: completeness,
					})
				}
			}
		}
		if fn := row.Stmt.GetCreateFunctionStmt(); fn != nil {
			declarations = append(declarations, SQLDeclaration{
				Kind:          "function",
				QualifiedName: extractNodeNames(fn.Funcname),
				ByteStart:     start,
				ByteEnd:       end,
				Excerpt:       excerpt,
				Completeness:  completeness,
			})
		}
		if create := row.Stmt.GetCreateStmt(); create != nil {
			declarations = append(declarations, SQLDeclaration{
				Kind:         "table",
				Relation:     makeRelation(create.Relation),
				ByteStart:    start,
				ByteEnd:      end,
				Excerpt:      excerpt,
				Completeness: completeness,
			})
		}
	}

	return SQLEvidenceResult{
		Version:      SQLEvidenceVersion,
		State:        "parsed",
		Declarations: declarations,
		Scope:        "Authored PostgreSQL declarations only. Migration execution, effective roles, policy composition and runtime authorization are not verified.",
	}
}

func LiteralResources(bodies []string) []LiteralResource {
	seen := map[string]bool{}
	out := []LiteralResource{}
	for _, body := range bodies {
		m, _ := literalResourceRe.FindStringMatch(body)
		for m != nil {
			method := m.GroupByNumber(1).String()
			name := m.GroupByNumber(3).String()
			kind := "collection"
			if method == "rpc" {
				kind = "function"
			} else if method == "from" {
				kind = "relation"
			}
			key := kind + ":" + name
			if !seen[key] {
				seen[key] = true
				out = append(out, LiteralResource{Kind: kind, Name: name})
			}
			m, _ = literalResourceRe.FindNextMatch(m)
		}
	}
	return out
}

func OwnsResource(decl SQLDeclaration, res LiteralResource) bool {
	if res.Kind == "relation" && decl.Relation != nil {
		parts := strings.Split(res.Name, ".")
		if len(parts) == 1 {
			return decl.Relation.Name == parts[0]
		}
		if len(parts) == 2 {
			return decl.Relation.Schema != nil && *decl.Relation.Schema == parts[0] && decl.Relation.Name == parts[1]
		}
		return false
	}
	if res.Kind == "function" && decl.Kind == "function" && len(decl.QualifiedName) > 0 {
		if strings.Contains(res.Name, ".") {
			return strings.Join(decl.QualifiedName, ".") == res.Name
		}
		return decl.QualifiedName[len(decl.QualifiedName)-1] == res.Name
	}
	return false
}

func AuthorizationInventory(rows []SQLRowInput, bodies []string) []AuthInventoryEntry {
	resources := LiteralResources(bodies)
	out := []AuthInventoryEntry{}
	for _, res := range resources {
		if res.Kind != "relation" {
			continue
		}
		decls := []SQLDeclaration{}
		for _, row := range rows {
			if row.SQLEvidence == nil {
				continue
			}
			for _, d := range row.SQLEvidence.Declarations {
				if (d.Kind == "policy" || d.Kind == "row-security") && OwnsResource(d, res) {
					cp := d
					cp.Excerpt = ""
					cp.Path = row.Path
					decls = append(decls, cp)
				}
			}
		}
		out = append(out, AuthInventoryEntry{
			Resource:           res.Name,
			Declarations:       decls,
			RuntimeEnforcement: "unverified",
			Interpretation:     "Only directly owned authored declarations are listed. A function referencing this relation, client query filter, comment or unrelated policy does not establish its authorization. An empty list means not established by this snapshot, not proven absent at runtime.",
		})
	}
	return out
}
