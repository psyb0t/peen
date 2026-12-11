package models

import "github.com/google/uuid"

// TurnOpeningNotice retains the ordered notice snapshot accepted with a turn.
type TurnOpeningNotice struct {
	SessionID      uuid.UUID
	TurnID         uuid.UUID `gorm:"primaryKey"`
	NoticeID       uuid.UUID `gorm:"primaryKey"`
	SourceSequence int64
}

func (TurnOpeningNotice) TableName() string {
	return "turn_opening_notices"
}
