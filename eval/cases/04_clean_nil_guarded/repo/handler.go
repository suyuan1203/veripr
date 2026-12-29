package case04

import "fmt"

func Greeting(id string) (string, error) {
	u, err := GetUser(id)
	if err != nil {
		return "", err
	}
	if u == nil {
		return "Hello, guest", nil
	}
	return fmt.Sprintf("Hello, %s", u.Name), nil
}
