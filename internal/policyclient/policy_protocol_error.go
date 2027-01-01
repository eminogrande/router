package policyclient

type PolicyProtocolError struct {
	Err error
}

func (e *PolicyProtocolError) Error() string {
	return e.Err.Error()
}

func (e *PolicyProtocolError) Unwrap() error {
	return e.Err
}

func (e *PolicyProtocolError) SidecarProtocol() bool {
	return true
}

func protocolError(err error) error {
	return &PolicyProtocolError{Err: err}
}
