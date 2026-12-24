// Package contract holds the request and response types generated from the Valibot schemas. wt-deploy regenerates them before a component build; go generate ./contract/ does the same from the app directory.
package contract

//go:generate go run -C ../../../deploy . contract --dir ../example/guestbook
