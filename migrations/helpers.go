// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// createCollection saves a collection and merges missing fields/indexes when
// it already exists. The merge makes migrations idempotent: a database created
// before a schema field was added is upgraded instead of failing with
// "collection name must be unique".
func createCollection(app core.App, c *core.Collection) error {
	if c.Fields.GetByName("created") == nil {
		c.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true, System: true})
	}
	if c.Fields.GetByName("updated") == nil {
		c.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true, System: true})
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

// dropCollection deletes a collection by name, ignoring "not found".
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

func longText(name string) *core.TextField {
	return &core.TextField{Name: name, Max: 200_000}
}

func number(name string) *core.NumberField {
	return &core.NumberField{Name: name}
}

func integer(name string) *core.NumberField {
	return &core.NumberField{Name: name, OnlyInt: true}
}

func boolean(name string) *core.BoolField {
	return &core.BoolField{Name: name}
}

func date(name string) *core.DateField {
	return &core.DateField{Name: name}
}

func jsonField(name string) *core.JSONField {
	return &core.JSONField{Name: name, MaxSize: 4 << 20}
}

func selectOne(name string, values ...string) *core.SelectField {
	return &core.SelectField{Name: name, Values: values, MaxSelect: 1}
}

func relation(app core.App, name, target string, maxSelect int, cascade bool) (*core.RelationField, error) {
	c, err := app.FindCollectionByNameOrId(target)
	if err != nil {
		return nil, fmt.Errorf("resolve relation target %s: %w", target, err)
	}
	return &core.RelationField{
		Name:          name,
		CollectionId:  c.Id,
		MaxSelect:     maxSelect,
		CascadeDelete: cascade,
	}, nil
}

// addField adds one field to an existing collection if it is missing. It is
// used by additive migrations so an upgrade is idempotent and does not have
// to recreate collections owned by earlier migrations.
func addField(app core.App, collection string, field core.Field) error {
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return fmt.Errorf("load collection %s: %w", collection, err)
	}
	if c.Fields.GetByName(field.GetName()) != nil {
		return nil
	}
	c.Fields.Add(field)
	if err := app.Save(c); err != nil {
		return fmt.Errorf("add field %s.%s: %w", collection, field.GetName(), err)
	}
	return nil
}

func removeField(app core.App, collection, field string) error {
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return nil
	}
	if c.Fields.GetByName(field) == nil {
		return nil
	}
	c.Fields.RemoveByName(field)
	return app.Save(c)
}
