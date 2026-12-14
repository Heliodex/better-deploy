package shared

type (
	// Data is a request or response that checks itself. The server and the browser run the same Validate.
	Data interface {
		Validate() error
	}

	// RemoteFunc names an API route and ties its request and response types together, so a caller cannot pair the wrong types with it.
	RemoteFunc[ReqType, ResType Data] struct {
		Name string
		Callback func(ReqType) ResType
	}
)
