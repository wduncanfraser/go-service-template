package authorization

import (
	"testing"

	openfga "github.com/openfga/go-sdk"
	"github.com/stretchr/testify/assert"
)

func ref(t, relation string, wildcard bool) openfga.RelationReference {
	r := openfga.RelationReference{Type: t}
	if relation != "" {
		r.Relation = &relation
	}
	if wildcard {
		r.Wildcard = &map[string]any{}
	}
	return r
}

func typeDef(name string, relations map[string][]openfga.RelationReference) openfga.TypeDefinition {
	d := openfga.TypeDefinition{Type: name}
	if len(relations) > 0 {
		metadata := map[string]openfga.RelationMetadata{}
		for relation, refs := range relations {
			metadata[relation] = openfga.RelationMetadata{DirectlyRelatedUserTypes: &refs}
		}
		d.Metadata = &openfga.Metadata{Relations: &metadata}
	}
	return d
}

// This template's model, plus a self-referencing folder and a doc shared with users, everyone and team members.
func testModel() openfga.AuthorizationModel {
	user := ref("user", "", false)
	return openfga.AuthorizationModel{TypeDefinitions: []openfga.TypeDefinition{
		typeDef("user", nil),
		typeDef("team", map[string][]openfga.RelationReference{"member": {user}}),
		typeDef("todo_list", map[string][]openfga.RelationReference{"owner": {user}, "viewer": {user}}),
		typeDef("todo", map[string][]openfga.RelationReference{"parent_list": {ref("todo_list", "", false)}}),
		typeDef("folder", map[string][]openfga.RelationReference{"parent": {ref("folder", "", false)}}),
		typeDef("doc", map[string][]openfga.RelationReference{
			"viewer": {user, ref("user", "", true), ref("team", "member", false)},
		}),
	}}
}

func TestChildLinks(t *testing.T) {
	links := childLinks(testModel())

	assert.Equal(t, []childLink{{objectType: "todo", relation: "parent_list"}}, links["todo_list"],
		"a list's links are its todos' parent_list")
	assert.Empty(t, links["todo"], "nothing points at a todo")
	assert.Equal(t, []childLink{{objectType: "folder", relation: "parent"}}, links["folder"],
		"a self-referencing relation links a type to itself")
	assert.Equal(t, []childLink{{objectType: "doc", relation: "viewer", userRelation: "member"}}, links["team"],
		"a userset reference reads the resource's userset")
	assert.Equal(t, []childLink{
		{objectType: "doc", relation: "viewer"},
		{objectType: "team", relation: "member"},
		{objectType: "todo_list", relation: "owner"},
		{objectType: "todo_list", relation: "viewer"},
	}, links["user"], "a wildcard names no resource")
}

func TestChildLinkUser(t *testing.T) {
	assert.Equal(t, "team:t1#member", childLink{objectType: "doc", relation: "viewer", userRelation: "member"}.user("team:t1"))
	assert.Equal(t, "todo_list:l1", childLink{objectType: "todo", relation: "parent_list"}.user("todo_list:l1"))
}
