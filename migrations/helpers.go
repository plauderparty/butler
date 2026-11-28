// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// createCollection saves a collection and wraps the error with its name.
func createCollection(app core.App, c *core.Collection) error {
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
