package trip

import (
	"github.com/google/uuid"

	domain "github.com/zhelnovape/template/internal/domain/trip"
)

func ParseID(field, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, &domain.ValidationError{Field: field, Reason: "must be a valid UUID"}
	}
	return id, nil
}
