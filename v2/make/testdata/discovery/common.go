package entities

import (
	orm "gorm.io/gorm"
	"time"
)

type BaseID struct {
	ID int64 `gorm:"primaryKey"`
}
type Stamps struct {
	CreatedAt time.Time
	DeletedAt orm.DeletedAt
}
type AccountState int8
type Address struct {
	ID, AccountID int64
	City          string
}
type Account struct {
	BaseID
	State     AccountState
	Addresses []Address
	Profile   *Profile `gorm:"foreignKey:AccountID;references:ID"`
}

func (*Account) TableName() string { return "customers" }
