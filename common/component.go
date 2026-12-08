package common

import (
	"fmt"
	"os"
)

const (
	ComponentAll        = "all"
	ComponentGateway    = "gateway"
	ComponentManagement = "management"
	ComponentSync       = "sync"
	ComponentTrace      = "trace"
	ComponentJobs       = "jobs"
	ComponentMigrate    = "migrate"
)

// AppComponent selects this process's responsibilities, independently of its node topology.
var AppComponent = ComponentAll

func InitAppComponent() error {
	component := os.Getenv("APP_COMPONENT")
	if component == "" {
		component = ComponentAll
	}
	switch component {
	case ComponentAll, ComponentGateway, ComponentManagement, ComponentSync, ComponentTrace, ComponentJobs, ComponentMigrate:
		AppComponent = component
		return nil
	default:
		return fmt.Errorf("unsupported APP_COMPONENT %q", component)
	}
}

func ComponentEnabled(component string) bool {
	return AppComponent == ComponentAll || AppComponent == component
}
