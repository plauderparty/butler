// SPDX-License-Identifier: GPL-3.0-or-later

package migrations

import (
	"fmt"
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/plauderparty/butler/internal/pb"
)

func createCollection(app core.App, desired *core.Collection) error {
	if desired.Fields.GetByName(pb.FieldCreated) == nil {
		desired.Fields.Add(&core.AutodateField{Name: pb.FieldCreated, OnCreate: true, System: true})
	}
	if desired.Fields.GetByName(pb.FieldUpdated) == nil {
		desired.Fields.Add(&core.AutodateField{Name: pb.FieldUpdated, OnCreate: true, OnUpdate: true, System: true})
	}
	existing, err := app.FindCollectionByNameOrId(desired.Name)
	if err != nil {
		if err := app.Save(desired); err != nil {
			return fmt.Errorf("create collection %s: %w", desired.Name, err)
		}
		return nil
	}
	changed := false
	for _, field := range desired.Fields {
		current := existing.Fields.GetByName(field.GetName())
		if current == nil {
			existing.Fields.Add(field)
			changed = true
			continue
		}
		if mergeField(current, field) {
			changed = true
		}
	}
	for _, index := range desired.Indexes {
		name := indexName(index)
		replaced := false
		for i, current := range existing.Indexes {
			if name != "" && indexName(current) == name {
				if current != index {
					existing.Indexes[i] = index
					changed = true
				}
				replaced = true
				break
			}
		}
		if !replaced {
			existing.Indexes = append(existing.Indexes, index)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := app.Save(existing); err != nil {
		return fmt.Errorf("merge collection %s: %w", desired.Name, err)
	}
	return nil
}

func mergeField(current, desired core.Field) bool {
	switch dst := current.(type) {
	case *core.TextField:
		src, ok := desired.(*core.TextField)
		if !ok {
			return false
		}
		if dst.Required == src.Required && dst.Max == src.Max {
			return false
		}
		dst.Required, dst.Max = src.Required, src.Max
		return true
	case *core.NumberField:
		src, ok := desired.(*core.NumberField)
		if !ok {
			return false
		}
		if dst.OnlyInt == src.OnlyInt && dst.Required == src.Required {
			return false
		}
		dst.OnlyInt, dst.Required = src.OnlyInt, src.Required
		return true
	case *core.BoolField:
		src, ok := desired.(*core.BoolField)
		if !ok || dst.Required == src.Required {
			return false
		}
		dst.Required = src.Required
		return true
	case *core.DateField:
		src, ok := desired.(*core.DateField)
		if !ok || dst.Required == src.Required {
			return false
		}
		dst.Required = src.Required
		return true
	case *core.JSONField:
		src, ok := desired.(*core.JSONField)
		if !ok || dst.MaxSize == src.MaxSize && dst.Required == src.Required {
			return false
		}
		dst.MaxSize, dst.Required = src.MaxSize, src.Required
		return true
	case *core.SelectField:
		src, ok := desired.(*core.SelectField)
		if !ok {
			return false
		}
		if slices.Equal(dst.Values, src.Values) && dst.MaxSelect == src.MaxSelect && dst.Required == src.Required {
			return false
		}
		dst.Values = append([]string(nil), src.Values...)
		dst.MaxSelect, dst.Required = src.MaxSelect, src.Required
		return true
	default:
		return false
	}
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
