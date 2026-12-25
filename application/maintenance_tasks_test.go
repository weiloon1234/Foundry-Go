package application

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/fault"
)

// Attachments are cleaned only where an application asks for it with an interval of
// their own: a job of the application may already run the same sweep.
func TestAttachmentMaintenanceNeedsItsOwnInterval(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*FeatureSettings)
		want   bool
	}{
		"defaults": {change: func(f *FeatureSettings) { f.Maintenance.Defaults.Interval = time.Minute }},
		"interval": {change: func(f *FeatureSettings) { f.Maintenance.Attachments.Interval = time.Minute }, want: true},
		"disabled": {change: func(f *FeatureSettings) {
			f.Maintenance.Attachments.Interval, f.Maintenance.Attachments.Disabled = time.Minute, true
		}},
		"without attachments": {change: func(f *FeatureSettings) {
			f.Maintenance.Attachments.Interval, f.Attachments.Enabled = time.Minute, false
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := DefaultSettings()
			s.Features.Attachments.Enabled = true
			test.change(&s.Features)
			tasks, err := frameworkMaintenanceTasks(s, clock.System{})
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.ContainsFunc(tasks, func(task maintenanceTask) bool { return task.name == "attachments" }); got != test.want {
				t.Fatal("attachment cleanup is scheduled:", got)
			}
		})
	}
	s := DefaultSettings()
	s.Features.Attachments.Enabled = true
	s.Features.Maintenance.Attachments = MaintenanceTaskSettings{Interval: time.Minute, Batch: attachments.MaxReconcileBatch}
	if _, err := frameworkMaintenanceTasks(s, clock.System{}); err != nil {
		t.Fatal("largest batch was refused", err)
	}
	s.Features.Maintenance.Attachments.Batch++
	if _, err := frameworkMaintenanceTasks(s, clock.System{}); !errors.Is(err, fault.Invalid) {
		t.Fatal("batch above the bound of the sweep was accepted", err)
	}
}
