package boltserver

func validateNewUserName(name string) error {
	if name == "" {
		return argumentError("The provided username is empty.")
	}
	for _, char := range name {
		if char <= ' ' || char > '~' || char == ',' || char == ':' {
			return argumentError("Username '%s' contains illegal characters.\nUse ascii characters that are not ',', ':' or whitespaces.", name)
		}
	}
	return nil
}

func isOwnUser(requester *connState, name string) bool {
	return requester != nil && requester.principal == name
}
