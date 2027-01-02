package main

import (
	"fmt"
	"slices"
)

// ======== Properties ========

// The wrench on a subvolume or dataset. Destructive mode only.

var onOff = []string{"on", "off"}

// property is one for the page. Value is "" when not set here; then Now is what it is.
type property struct {
	Name    string   `json:"name"`
	Value   string   `json:"value"`
	Now     string   `json:"now"`
	Options []string `json:"options"`
}

func makeProperty(propertyName, value, currentValue string, options ...string) property {
	if !slices.Contains(options, value) {
		options = append(slices.Clone(options), value)
	}
	return property{propertyName, value, currentValue, options}
}

func (q *request) listProperties() ([]property, error) {
	switch {
	case !q.isLiveItem() || q.item.Recv || q.item.Prev != "":
		return nil, errUnknownItem
	case q.pool.FS == "zfs":
		return zfsListProperties(q.pool.datasetName(q.relPath), q.relPath == "")
	}
	return btrfsListProperties(string(q.item.Mnt), q.relPath == "", q.item.RO)
}

func showProperties(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	properties, err := req.listProperties()
	return jsonObject{"props": properties}, err
}

func saveProperties(req *request) (any, error) {
	if err := checkDestructive(); err != nil {
		return nil, err
	}
	newValues, oldValues, err := req.parsePostedProperties()
	if err != nil {
		return nil, err
	}
	if req.pool.FS == "zfs" {
		return okReply, zfsSetProperties(req.pool.datasetName(req.relPath), newValues)
	}
	return okReply, btrfsSetProperties(string(req.item.Mnt), newValues, oldValues)
}

// parsePostedProperties reads the ones to change, checked, and gives what all were.
func (q *request) parsePostedProperties() (newValues, oldValues map[string]string, err error) {
	properties, err := q.listProperties()
	if err == nil {
		err = q.readFields("props", &newValues)
	}
	if err != nil {
		return nil, nil, err
	}
	oldValues = map[string]string{}
	for _, property := range properties {
		oldValues[property.Name] = property.Value
	}
	for name, value := range newValues {
		if !slices.ContainsFunc(properties, func(property property) bool { return property.Name == name && slices.Contains(property.Options, value) }) {
			return nil, nil, fmt.Errorf("Bad value for %s", name)
		}
	}
	return newValues, oldValues, nil
}
