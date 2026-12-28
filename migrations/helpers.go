// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
)

func createCollection(app core.App, c *core.Collection) error {
	if c.Fields.GetByName(pb.FieldCreated) == nil {
		c.Fields.Add(&core.AutodateField{Name: pb.FieldCreated, OnCreate: true, System: true})
	}
	if c.Fields.GetByName(pb.FieldUpdated) == nil {
		c.Fields.Add(&core.AutodateField{Name: pb.FieldUpdated, OnCreate: true, OnUpdate: true, System: true})
	}
	if existing, err := app.FindCollectionByNameOrId(c.Name); err == nil {
		changed := false
		for _, field := range c.Fields {
			if existing.Fields.GetByName(field.GetName()) == nil {
				existing.Fields.Add(field)
				changed = true
			}
		}
		for _, index := range c.Indexes {
			if !slices.Contains(existing.Indexes, index) {
				existing.Indexes = append(existing.Indexes, index)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		if err := app.Save(existing); err != nil {
			return fmt.Errorf("merge collection %s: %w", c.Name, err)
		}
		return nil
	}
	if err := app.Save(c); err != nil {
		return fmt.Errorf("create collection %s: %w", c.Name, err)
	}
	return nil
}

func dropCollection(app core.App, name string) error {
	c, err := app.FindCollectionByNameOrId(name)
	if err != nil {
		return nil
	}
	if err := app.Delete(c); err != nil {
		return fmt.Errorf("delete collection %s: %w", name, err)
	}
	return nil
}

func text(name string, required bool) *core.TextField {
	return &core.TextField{Name: name, Required: required}
}
func longText(name string) *core.TextField  { return &core.TextField{Name: name, Max: 200_000} }
func number(name string) *core.NumberField  { return &core.NumberField{Name: name} }
func integer(name string) *core.NumberField { return &core.NumberField{Name: name, OnlyInt: true} }
func boolean(name string) *core.BoolField   { return &core.BoolField{Name: name} }
func date(name string) *core.DateField      { return &core.DateField{Name: name} }
func jsonField(name string) *core.JSONField { return &core.JSONField{Name: name, MaxSize: 8 << 20} }
func selectOne(name string, values ...string) *core.SelectField {
	return &core.SelectField{Name: name, Values: values, MaxSelect: 1}
}
