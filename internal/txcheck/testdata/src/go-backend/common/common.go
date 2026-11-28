package common

type Tx struct{}

func NewTx() (*Tx, error)      { return &Tx{}, nil }
func (tx *Tx) Commit() error   { return nil }
func (tx *Tx) Rollback() error { return nil }
