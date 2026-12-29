package case04

type User struct {
	Name string
}

func GetUser(id string) (*User, error) {
	if id == "1" {
		return &User{Name: "Alice"}, nil
	}
	return nil, nil
}
