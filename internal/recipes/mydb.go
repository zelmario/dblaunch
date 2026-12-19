package recipes

import (
	"fmt"

	"github.com/zelmario/dblaunch/internal/images"
	"github.com/zelmario/dblaunch/internal/plan"
)

// mydb is the MyDB server, a MySQL 8.4 build whose packages were published
// only as direct downloads under https://downloads.mydb.ru/. That storage
// bucket no longer exists (every package URL answers 404, checked on
// 2026-12-19), and there is no repository or image to install from. The
// keyword stays known, so the plan validates, and the deploy stops before
// any container is created with an error that says why.
func init() {
	register("mydb", Recipe{Image: mydbImage})
}

func mydbImage(n *plan.Node, c *plan.Component, o images.OS) (images.Install, error) {
	return images.Install{}, fmt.Errorf("mydb: MyDB packages are no longer published (https://downloads.mydb.ru/ " +
		"answers 404 for every package), so there is nothing to install. Use ps or mysql instead")
}
