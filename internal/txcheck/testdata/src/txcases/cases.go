package txcases

import api "go-backend/common"

func branches(ok bool) error {
	tx, err := api.NewTx()
	if err != nil {
		return err
	}
	if ok {
		return tx.Commit()
	}
	return tx.Rollback()
}

func earlyReturn(ok bool) error {
	tx, err := api.NewTx() // want "return without calling Commit or Rollback"
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return tx.Commit()
}

func uncheckedError() error {
	tx, err := api.NewTx() // want "return without calling Commit or Rollback"
	if err == nil {
		_ = tx
		return nil
	}
	return err
}

func defers() {
	tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
	defer tx.Rollback()
	defer tx.Commit()
}

func deferWithDecision() {
	tx, _ := api.NewTx()
	defer tx.Rollback()
	tx.Commit()
}

func panicPath(ok bool) {
	tx, _ := api.NewTx()
	if !ok {
		panic("failed")
	}
	tx.Commit()
}

func shadowedPanic(panic func()) {
	tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
	_ = tx
	panic()
}

func discarded() {
	_, err := api.NewTx() // want "discards the transaction"
	_ = err
	api.NewTx() // want "discards the transaction"
}

func loop(ok []bool) {
	for _, commit := range ok {
		tx, err := api.NewTx()
		if nil != err {
			continue
		}
		if commit {
			tx.Commit()
		} else {
			tx.Rollback()
		}
	}
}

func loopMayBeEmpty(items []int) {
	var tx, _ = api.NewTx() // want "return without calling Commit or Rollback"
	for range items {
		tx.Commit()
	}
}

func continueWithoutRollback(items []bool) {
	for _, skip := range items {
		tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
		if skip {
			continue
		}
		tx.Commit()
	}
}

func completeSwitch(choice int) {
	switch tx, err := (api.NewTx)(); choice {
	case 0:
		if err == nil {
			tx.Commit()
		}
	default:
		if err == nil {
			tx.Rollback()
		}
	}
}

func missingSwitchDefault(choice int) {
	tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
	switch choice {
	case 0:
		tx.Commit()
	case 1:
		tx.Rollback()
	}
}

func switchOnError() error {
	tx, err := api.NewTx()
	switch {
	case err != nil:
		return err
	default:
		return tx.Commit()
	}
}

func escapes(use func(*api.Tx), ch chan *api.Tx) (*api.Tx, error) {
	passed, _ := api.NewTx()
	use(passed)
	stored, _ := api.NewTx()
	saved = stored
	alias, _ := api.NewTx()
	copy := alias
	_ = copy
	collected, _ := api.NewTx()
	_ = []*api.Tx{collected}
	sent, _ := api.NewTx()
	ch <- sent
	captured, _ := api.NewTx()
	_ = func() { _ = captured }
	returned, err := api.NewTx()
	return returned, err
}

var saved *api.Tx

func storedDirectly() {
	saved, _ = api.NewTx()
}

func bareReturn() (tx *api.Tx, err error) {
	tx, err = api.NewTx()
	return
}

func returnDirectly() (*api.Tx, error) {
	return api.NewTx()
}

func escapeInOneBranch(transfer bool, use func(*api.Tx)) {
	tx, _ := api.NewTx()
	if transfer {
		use(tx)
	}
}

func capturedBeforeAssignment() {
	var tx *api.Tx
	_ = func() { _ = tx }
	tx, _ = api.NewTx()
}

func usedButNotTransferred() {
	tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
	if tx == nil {
		return
	}
	_ = tx
}

func nested() {
	_ = func() {
		tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
		_ = tx
	}
}

func otherTransaction(shadow bool) {
	tx, _ := api.NewTx() // want "return without calling Commit or Rollback"
	_ = tx
	if shadow {
		tx, _ := api.NewTx()
		tx.Commit()
	}
}

func reassignedError(step func() error) error {
	tx, err := api.NewTx() // want "return without calling Commit or Rollback"
	if err != nil {
		return err
	}
	err = step()
	if err != nil {
		return err
	}
	return tx.Commit()
}

func reusedError(value func() (int, error)) error {
	tx, err := api.NewTx() // want "return without calling Commit or Rollback"
	if err != nil {
		return err
	}
	n, err := value()
	if err != nil {
		return err
	}
	_ = n
	return tx.Commit()
}

func joinedError(dryRun bool, log func(), value func() (int, error)) error {
	tx, err := api.NewTx() // want "return without calling Commit or Rollback"
	if err != nil {
		return err
	}
	if dryRun {
		log()
	} else {
		_, err = value()
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func shadowedError(dryRun bool, step func() error) error {
	tx, err := api.NewTx()
	if !dryRun {
		err := step()
		_ = err
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
