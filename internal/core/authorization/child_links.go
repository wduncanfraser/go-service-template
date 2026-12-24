package authorization

import (
	"cmp"
	"slices"

	openfga "github.com/openfga/go-sdk"
)

// childLink is a relation through which other resources point at a resource: tuples
// <objectType>:<x>#<relation>@<type>:<id>, or ...@<type>:<id>#<userRelation> when the model relates a userset
// (e.g. [team#member]). This template's only one is a todo's parent_list, pointing at its todo_list.
type childLink struct {
	objectType   string
	relation     string
	userRelation string
}

// user is the Read filter's user for object (type:id), the resource the links point at.
func (l childLink) user(object string) string {
	if l.userRelation == "" {
		return object
	}
	return object + "#" + l.userRelation
}

// childLinks returns the childLinks of each type in model, keyed by the type they point at: for every relation, each
// type it may relate directly (its directly_related_user_types), except wildcards (type:*), which name no resource.
// So the model is the only place links are declared, and a new one is cleaned up without code changes.
func childLinks(model openfga.AuthorizationModel) map[string][]childLink {
	links := map[string][]childLink{}
	for _, definition := range model.TypeDefinitions {
		if definition.Metadata == nil || definition.Metadata.Relations == nil {
			continue
		}
		for relation, metadata := range *definition.Metadata.Relations {
			if metadata.DirectlyRelatedUserTypes == nil {
				continue
			}
			for _, ref := range *metadata.DirectlyRelatedUserTypes {
				if ref.Wildcard != nil {
					continue
				}
				link := childLink{objectType: definition.Type, relation: relation, userRelation: ref.GetRelation()}
				if !slices.Contains(links[ref.Type], link) {
					links[ref.Type] = append(links[ref.Type], link)
				}
			}
		}
	}
	for _, l := range links {
		slices.SortFunc(l, func(a, b childLink) int {
			return cmp.Or(
				cmp.Compare(a.objectType, b.objectType),
				cmp.Compare(a.relation, b.relation),
				cmp.Compare(a.userRelation, b.userRelation),
			)
		})
	}
	return links
}
