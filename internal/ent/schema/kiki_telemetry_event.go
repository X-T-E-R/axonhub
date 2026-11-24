package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/scopes"
)

// KikiTelemetryEvent stores opt-in, server-redacted client error telemetry
// submitted by Kiki desktop/CLI instances authenticated with a managed API key.
type KikiTelemetryEvent struct{ ent.Schema }

func (KikiTelemetryEvent) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }

func (KikiTelemetryEvent) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("created_at"),
		index.Fields("cohort", "created_at"),
		index.Fields("error_code", "created_at"),
		index.Fields("api_key_id", "created_at"),
	}
}

func (KikiTelemetryEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Int("project_id").Immutable(),
		field.Int("api_key_id").Immutable(),
		field.String("cohort").Default("").MaxLen(64).Immutable(),
		field.String("kiki_version").Default("").MaxLen(64).Immutable(),
		field.String("os").Default("").MaxLen(32).Immutable(),
		field.String("arch").Default("").MaxLen(32).Immutable(),
		field.String("category").MaxLen(32).Immutable(),
		field.String("event").Default("").MaxLen(128).Immutable(),
		field.String("error_code").Default("").MaxLen(128).Immutable(),
		field.Int("status_code").Default(0).Immutable(),
		field.String("model_id").Default("").MaxLen(128).Immutable(),
		field.String("tool_name").Default("").MaxLen(128).Immutable(),
		field.Int64("duration_ms").Default(0).Immutable(),
		field.String("message_redacted").Default("").MaxLen(512).Immutable(),
	}
}

func (KikiTelemetryEvent) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip()}
}

func (KikiTelemetryEvent) Policy() ent.Policy {
	return scopes.Policy{
		Query:    scopes.QueryPolicy{scopes.OwnerRule(), scopes.UserReadScopeRule(scopes.ScopeReadRequests)},
		Mutation: scopes.MutationPolicy{scopes.OwnerRule()},
	}
}
