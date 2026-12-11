package schema

import (
	"github.com/icinga/icinga-go-library/database"
	"github.com/icinga/icinga-go-library/types"
	"github.com/icinga/icinga-kubernetes/internal/kdatabase"
)

type Annotation struct {
	kdatabase.EntityStub
	Uuid         types.UUID
	ResourceUuid types.UUID
	Name         string
	// Value is stored as bytes. It must not be nil, even for an empty annotation,
	// because a nil slice is written as NULL and the column is NOT NULL.
	Value []byte
}

func (a Annotation) ID() database.ID {
	return a.Uuid
}
