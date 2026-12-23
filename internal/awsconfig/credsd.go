package awsconfig

import (
	"fmt"

	"gopkg.in/ini.v1"
)

// UseCredsd records that the session's sign-in is in credsd under credential:
// every profile of the session gets it as credential_daemon, unless it names
// one already, as the AWS CLI's own sign-in does.
func UseCredsd(session, credential string) error {
	return editSession(session, func(f *ini.File, sec *ini.Section) {
		sec.Key(KeyStorage).SetValue(StorageDaemon)
		sec.DeleteKey(keyKeptCredsd)
		for _, b := range blocks(f, profileBlock) {
			if value(b.sec, "sso_session") == session {
				joinCredsd(b.sec, credential)
			}
		}
	})
}

// joinCredsd has a profile block get its role from credential, unless it can't
// or names a credential already. An empty credential does nothing.
func joinCredsd(sec *ini.Section, credential string) {
	if p := profileFrom("", sec); credential != "" && p.FitsCredsd() && p.Credential == "" {
		sec.Key(keyCredential).SetValue(credential)
	}
}

// LeaveCredsd records that the session's sign-in is in files, and is to stay
// there: its profiles lose their credential_daemon.
func LeaveCredsd(session string) error {
	return editSession(session, func(f *ini.File, sec *ini.Section) {
		sec.Key(KeyStorage).SetValue(StorageFile)
		sec.DeleteKey(keyKeptCredsd)
		for _, b := range blocks(f, profileBlock) {
			if value(b.sec, "sso_session") == session {
				b.sec.DeleteKey(keyCredential)
			}
		}
	})
}

// ForgetCredsd drops the record that the session's sign-in is in credsd, for one
// with no profiles. It may move there again.
func ForgetCredsd(session string) error {
	return editSession(session, func(_ *ini.File, sec *ini.Section) {
		sec.DeleteKey(KeyStorage)
		sec.DeleteKey(keyKeptCredsd)
	})
}

// KeepCredsd records whether the user chose to stay with credsd while it is
// unavailable.
func KeepCredsd(session string, kept bool) error {
	return editSession(session, func(_ *ini.File, sec *ini.Section) {
		if kept {
			sec.Key(keyKeptCredsd).SetValue("true")
		} else {
			sec.DeleteKey(keyKeptCredsd)
		}
	})
}

// editSession applies edit to the config file, given its [sso-session] block
// for session.
func editSession(session string, edit func(*ini.File, *ini.Section)) error {
	f, err := load()
	if err != nil {
		return err
	}
	sec := lookup(f, ssoSessionBlock, session)
	if sec == nil {
		return fmt.Errorf("%s has no [sso-session %s] block", Path(), session)
	}
	edit(f, sec)
	return save(f)
}
