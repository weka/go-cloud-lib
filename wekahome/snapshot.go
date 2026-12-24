package wekahome

import (
	"context"
	"fmt"
	"time"
)

type Role string

const (
	RoleBackend      Role = "backends"
	RoleClient       Role = "clients"
	RoleDataServices Role = "data_services"
	RoleSmb          Role = "smb"
	RoleNfs          Role = "nfs"
	RoleS3           Role = "s3"
)

// MaintenanceKind says what the maintenance does to the VM, which decides whether its local disks survive
type MaintenanceKind string

const (
	MaintenanceLiveMigrate    MaintenanceKind = "live_migrate"
	MaintenanceReboot         MaintenanceKind = "reboot"
	MaintenanceRedeploy       MaintenanceKind = "redeploy"
	MaintenanceStop           MaintenanceKind = "stop"
	MaintenanceRetire         MaintenanceKind = "retire"
	MaintenanceTerminate      MaintenanceKind = "terminate"
	MaintenancePreempt        MaintenanceKind = "preempt"
	MaintenanceInfrastructure MaintenanceKind = "infrastructure"
	MaintenanceOther          MaintenanceKind = "other"
)

type MaintenanceStatus string

const (
	MaintenanceScheduled  MaintenanceStatus = "scheduled"
	MaintenanceInProgress MaintenanceStatus = "in_progress"
	MaintenanceCompleted  MaintenanceStatus = "completed"
	MaintenanceAdvisory   MaintenanceStatus = "advisory"
)

type MaintenanceEvent struct {
	Kind                    MaintenanceKind   `json:"kind"`
	Status                  MaintenanceStatus `json:"status"`
	ProviderType            string            `json:"provider_type"`
	EventId                 string            `json:"event_id,omitempty"`
	WindowStart             *time.Time        `json:"window_start,omitempty"`
	WindowEnd               *time.Time        `json:"window_end,omitempty"`
	LatestStart             *time.Time        `json:"latest_start,omitempty"`
	CanReschedule           *bool             `json:"can_reschedule,omitempty"`
	ExpectedDowntimeSeconds *int              `json:"expected_downtime_seconds,omitempty"`
	Reasons                 []string          `json:"reasons,omitempty"`
	Source                  string            `json:"source,omitempty"`
	Description             string            `json:"description,omitempty"`
}

type Instance struct {
	InstanceId        string             `json:"instance_id"`
	InstanceType      string             `json:"instance_type,omitempty"`
	TfVersion         string             `json:"tf_version,omitempty"`
	PartnerId         string             `json:"partner_id,omitempty"`
	MaintenanceEvents []MaintenanceEvent `json:"maintenance_events,omitempty"`
}

type Snapshot struct {
	TfVersion        string     `json:"tf_version,omitempty"`
	ModuleName       string     `json:"module_name,omitempty"`
	DeploymentMethod string     `json:"deployment_method,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	Region           string     `json:"region,omitempty"`
	Zone             string     `json:"zone,omitempty"`
	InstanceType     string     `json:"instance_type,omitempty"`
	PartnerId        string     `json:"partner_id,omitempty"`
	ClusterId        string     `json:"cluster_id,omitempty"`
	Backends         []Instance `json:"backends,omitempty"`
	Clients          []Instance `json:"clients,omitempty"`
	DataServices     []Instance `json:"data_services,omitempty"`
	Smb              []Instance `json:"smb,omitempty"`
	Nfs              []Instance `json:"nfs,omitempty"`
	S3               []Instance `json:"s3,omitempty"`
}

func (s *Snapshot) lists() []*[]Instance {
	return []*[]Instance{&s.Backends, &s.Clients, &s.DataServices, &s.Smb, &s.Nfs, &s.S3}
}

func (s *Snapshot) roleList(role Role) *[]Instance {
	switch role {
	case RoleBackend:
		return &s.Backends
	case RoleClient:
		return &s.Clients
	case RoleDataServices:
		return &s.DataServices
	case RoleSmb:
		return &s.Smb
	case RoleNfs:
		return &s.Nfs
	case RoleS3:
		return &s.S3
	}
	return nil
}

// Add appends to the role's list. WEKA Home rejects the whole snapshot when an
// instance_id appears twice, even across roles, so that is an error here.
func (s *Snapshot) Add(role Role, instance Instance) error {
	if instance.InstanceId == "" {
		return fmt.Errorf("instance without instance_id")
	}
	list := s.roleList(role)
	if list == nil {
		return fmt.Errorf("unknown role %q", role)
	}
	for _, l := range s.lists() {
		for _, existing := range *l {
			if existing.InstanceId == instance.InstanceId {
				return fmt.Errorf("duplicate instance_id %q", instance.InstanceId)
			}
		}
	}
	*list = append(*list, instance)
	return nil
}

func (s *Snapshot) Len() int {
	n := 0
	for _, l := range s.lists() {
		n += len(*l)
	}
	return n
}

type Source struct {
	Role Role
	List func(ctx context.Context) ([]Instance, error)
}

// BuildSnapshot adds every source's instances to snapshot and returns it.
func BuildSnapshot(ctx context.Context, snapshot Snapshot, sources []Source) (Snapshot, error) {
	for _, source := range sources {
		instances, err := source.List(ctx)
		if err != nil {
			// WEKA Home marks every instance missing from a snapshot as deleted, so a partial list must not be sent.
			return snapshot, fmt.Errorf("failed listing %s instances: %w", source.Role, err)
		}
		for _, instance := range instances {
			if err := snapshot.Add(source.Role, instance); err != nil {
				return snapshot, err
			}
		}
	}
	return snapshot, nil
}
