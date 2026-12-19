package app

// SetAuthzFeegrantActivationHeight lets external tests (package
// app_test, which can import wallet without an import cycle) run a
// chain with x/authz and x/feegrant live from genesis.
func SetAuthzFeegrantActivationHeight(h int64) (restore func()) {
	orig := authzFeegrantActivationHeight
	authzFeegrantActivationHeight = h
	return func() { authzFeegrantActivationHeight = orig }
}

// SetCappedSendAuthzHeight lets tests open the capped-grant gate at a
// small aether-1 height. The shipped constant stays unset.
func SetCappedSendAuthzHeight(h int64) (restore func()) {
	orig := cappedSendAuthzHeight
	cappedSendAuthzHeight = h
	return func() { cappedSendAuthzHeight = orig }
}

// JobBoardAddress is every bond's payee, for external tests.
func JobBoardAddress() string { return jobBoardAddress().String() }
