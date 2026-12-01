package repo

import (
	"testing"

	"go-backend/internal/store/model"
)

func TestListUsersPageFiltersAndPaginatesInStableOrder(t *testing.T) {
	r := openCascadeRepo(t, "users-page.db")
	for i, name := range []string{"alpha", "beta_1", "beta_2", "gamma", "beta%literal"} {
		user := model.User{ID: int64(i + 2), User: name, Pwd: "unused", RoleID: 1, Status: 1}
		if err := r.db.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := r.db.Create(&model.User{ID: 99, User: "admin", Pwd: "unused", RoleID: 0, Status: 1}).Error; err != nil {
		t.Fatal(err)
	}

	page, err := r.ListUsersPage(1, 2, "BETA")
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || page[0]["user"] != "beta%literal" || page[1]["user"] != "beta_2" {
		t.Fatalf("first page = %#v, want beta%%literal then beta_2", page)
	}
	last, err := r.ListUsersPage(2, 2, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if len(last) != 1 || last[0]["user"] != "beta_1" {
		t.Fatalf("second page = %#v, want only beta_1", last)
	}
	literal, err := r.ListUsersPage(1, 20, "beta%")
	if err != nil {
		t.Fatal(err)
	}
	if len(literal) != 1 || literal[0]["user"] != "beta%literal" {
		t.Fatalf("literal wildcard search = %#v, want one literal match", literal)
	}
}
