package boltserver

import (
	"context"
	"slices"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/config"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/notifications"
)

func TestClientsFilterNotifications(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	ctx := context.Background()
	type filter struct {
		least    notifications.NotificationMinimumSeverityLevel
		disabled notifications.NotificationDisabledCategories
	}
	warnings := filter{least: notifications.WarningLevel}
	noDeprecations := filter{disabled: notifications.DisableCategories(notifications.Deprecation)}
	nothingDisabled := filter{disabled: notifications.DisableNoCategories()}
	all := []string{"DEPRECATION", "PERFORMANCE"}
	for _, test := range []struct {
		name            string
		driver, session filter
		want            []string
	}{
		{"none", filter{}, filter{}, all},
		{"severity of the driver", warnings, filter{}, []string{"DEPRECATION"}},
		{"off", filter{least: notifications.DisabledLevel}, filter{}, nil},
		{"category of the driver", noDeprecations, filter{}, []string{"PERFORMANCE"}},
		{"severity of the session", filter{least: notifications.DisabledLevel}, warnings, []string{"DEPRECATION"}},
		{"category of the session", filter{}, noDeprecations, []string{"PERFORMANCE"}},
		{"both", warnings, noDeprecations, nil},
		{"session enables what the driver disables", noDeprecations, nothingDisabled, all},
	} {
		t.Run(test.name, func(t *testing.T) {
			driver, err := neo4j.NewDriverWithContext(uri, neo4j.NoAuth(), func(c *config.Config) {
				c.NotificationsMinSeverity, c.NotificationsDisabledCategories = test.driver.least, test.driver.disabled
			})
			if err != nil {
				t.Fatal(err)
			}
			defer driver.Close(ctx)
			session := driver.NewSession(ctx, neo4j.SessionConfig{
				NotificationsMinSeverity: test.session.least, NotificationsDisabledCategories: test.session.disabled,
			})
			defer session.Close(ctx)
			check := func(place string, result neo4j.ResultWithContext, err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				summary, err := result.Consume(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, notification := range summary.Notifications() {
					got = append(got, string(notification.Category()))
				}
				slices.Sort(got)
				if !slices.Equal(got, test.want) {
					t.Errorf("%s: got %v, want %v", place, got, test.want)
				}
			}
			const query = "MATCH (a), (b) RETURN id(a), count(*)"
			result, err := session.Run(ctx, query, nil)
			check("alone", result, err)
			transaction, err := session.BeginTransaction(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer transaction.Close(ctx)
			result, err = transaction.Run(ctx, query, nil)
			check("in a transaction", result, err)
		})
	}
}
