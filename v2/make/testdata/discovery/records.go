package entities

import clock "time"

const prefix = "user_"
const profiles = prefix + "profiles"

type AccountRef = Account
type Profile struct {
	BaseID
	Stamps    `gorm:"embeddedPrefix:audit_"`
	AccountID int64       `gorm:"column:user_id;uniqueIndex;not null"`
	Account   *AccountRef `gorm:"foreignKey:AccountID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	LastLogin *clock.Time
	Ignored   string `gorm:"-"`
	private   string
}

func (Profile) TableName() string { return profiles }
func init()                       { panic("model code must never run") }
