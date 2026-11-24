package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/scopes"
)

// PortalSubscription binds one portal user and project to one personal API key
// and an HMAC-derived dynamic Kiki subscription token. Raw tokens are never
// stored in the database.
type PortalSubscription struct{ ent.Schema }

func (PortalSubscription) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }

func (PortalSubscription) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("user_id", "project_id").Unique(),
		index.Fields("api_key_id"),
	}
}

func (PortalSubscription) Fields() []ent.Field {
	return []ent.Field{
		field.Int("user_id").Immutable(),
		field.Int("project_id").Immutable(),
		field.Int("api_key_id"),
		field.String("nonce").Sensitive().MinLen(64).MaxLen(64),
		field.Int("secret_version").Default(1).Positive(),
		field.String("token_digest").Unique().Sensitive().MinLen(64).MaxLen(64),
	}
}

func (PortalSubscription) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("user", User.Type).
			Field("user_id").
			Required().
			Unique().
			Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("project", Project.Type).
			Field("project_id").
			Required().
			Unique().
			Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("api_key", APIKey.Type).
			Field("api_key_id").
			Required().
			Unique().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (PortalSubscription) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip()}
}

func (PortalSubscription) Policy() ent.Policy {
	return scopes.Policy{
		Query:    scopes.QueryPolicy{scopes.OwnerRule()},
		Mutation: scopes.MutationPolicy{scopes.OwnerRule()},
	}
}
