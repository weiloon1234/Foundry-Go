package relationshipfilters

import (
	"testing"

	"foundry.test/consumer/internal/queryfixture"
	"foundry.test/consumer/models"
	teams "foundry.test/consumer/nestedbindings"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

// A team whose only project is soft-deleted counts as empty for orm.Has, but its
// project row still refers to it, so the deletion of the guide keeps the team.
func TestPostgresDeleteWithoutRelated(t *testing.T) {
	queryfixture.Run(t, func(tx *database.Tx, _ []models.User) error {
		ctx, team, project := t.Context(), teams.TeamRecords, teams.ProjectRecords
		for _, sql := range []string{
			`CREATE TABLE teams (id uuid PRIMARY KEY, name text NOT NULL)`,
			`CREATE TABLE projects (id uuid PRIMARY KEY, team_id uuid NOT NULL REFERENCES teams (id), slug text NOT NULL, enabled boolean NOT NULL, deleted_at timestamptz)`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		for _, name := range []string{"active", "archived", "empty"} {
			created, err := orm.Insert(ctx, tx, team.Table, orm.Set(team.Name, name))
			if err != nil {
				return err
			}
			if name == "empty" {
				continue
			}
			child, err := orm.Insert(ctx, tx, project.Table, orm.Set(project.TeamID, created.ID), orm.Set(project.Slug, "only"), orm.Set(project.Enabled, true))
			if err != nil {
				return err
			}
			if name == "archived" {
				if _, err := orm.Delete(ctx, tx, project.Query(), project.Key(), child.ID); err != nil {
					return err
				}
			}
		}
		withoutActive := team.Query().Where(orm.Not(orm.Has(teams.TeamLinks.Projects)))
		if count, err := orm.Count(ctx, tx, withoutActive); err != nil || count != 2 {
			t.Error("teams without a visible project", count, err)
		}
		if deleted, err := deleteEmptyTeams(ctx, tx); err != nil || deleted != 1 {
			t.Error("teams without any project", deleted, err)
		}
		if left, err := orm.Count(ctx, tx, team.Query()); err != nil || left != 2 {
			t.Error("teams after the deletion", left, err)
		}
		return nil
	})
}
