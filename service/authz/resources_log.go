package authz

const (
	ResourceRequestDetail = "request_detail"
	ResourceLogTotals     = "log_totals"
)

var (
	RequestDetailRead = Permission{Resource: ResourceRequestDetail, Action: ActionRead}
	LogTotalsRead     = Permission{Resource: ResourceLogTotals, Action: ActionRead}
)

// Which users are recorded and the deletion of their records are no permission:
// they stay with root. The totals have no admin default: only an administrator
// whom root grants them with a per-user allow row sees them.
func init() {
	RegisterResource(ResourceDefinition{
		Resource: ResourceRequestDetail,
		LabelKey: "Detailed logs",
		Actions: []ActionDefinition{{
			Action:         ActionRead,
			LabelKey:       "View",
			DescriptionKey: "View the saved requests and answers of users whose detailed logs root turned on.",
			DefaultRoles:   []string{BuiltInRoleAdmin},
		}},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourceLogTotals,
		LabelKey: "Site-wide usage totals",
		Actions: []ActionDefinition{{
			Action:         ActionRead,
			LabelKey:       "View",
			DescriptionKey: "View the total usage, RPM and TPM above the usage logs of all users, the dashboard of all users, and how much each channel, user and model used.",
		}},
	})
}
