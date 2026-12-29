package case01

import "fmt"

func Greeting(id string) (string, error) {
	u, err := GetUser(id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Hello, %s", u.Name), nil
}
