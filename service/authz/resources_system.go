package authz

// The system resources cover the console areas that were root only before
// they were delegated to admins: system settings, plugins, operations and
// model audit. The payment gateway stays root only: it has no admin default,
// root grants it to one admin with a per-user allow row, and a deputy admin
// never holds it (Recharge). Their names and actions are also the access
// token scopes of the routes they guard, so stored scopes such as option:read
// keep their meaning.
const (
	ResourceOption         = "option"
	ResourcePlugin         = "plugin"
	ResourceOps            = "ops"
	ResourceModelAudit     = "model_audit"
	ResourcePaymentGateway = "payment_gateway"
)

var (
	OptionRead          = Permission{Resource: ResourceOption, Action: ActionRead}
	OptionWrite         = Permission{Resource: ResourceOption, Action: ActionWrite}
	PluginRead          = Permission{Resource: ResourcePlugin, Action: ActionRead}
	PluginWrite         = Permission{Resource: ResourcePlugin, Action: ActionWrite}
	OpsRead             = Permission{Resource: ResourceOps, Action: ActionRead}
	OpsWrite            = Permission{Resource: ResourceOps, Action: ActionWrite}
	ModelAuditRead      = Permission{Resource: ResourceModelAudit, Action: ActionRead}
	ModelAuditWrite     = Permission{Resource: ResourceModelAudit, Action: ActionWrite}
	PaymentGatewayRead  = Permission{Resource: ResourcePaymentGateway, Action: ActionRead}
	PaymentGatewayWrite = Permission{Resource: ResourcePaymentGateway, Action: ActionWrite}
)

func init() {
	admin := []string{BuiltInRoleAdmin}
	RegisterResource(ResourceDefinition{
		Resource: ResourceOption,
		LabelKey: "System settings",
		Actions: []ActionDefinition{
			{
				Action:         ActionRead,
				LabelKey:       "View",
				DescriptionKey: "View every system settings section except the payment gateway, including custom OAuth providers and price sync sources.",
				DefaultRoles:   admin,
			},
			{
				Action:         ActionWrite,
				LabelKey:       "Edit",
				DescriptionKey: "Change every system settings section except the payment gateway, including sign-in methods, email delivery and security limits. Billing sections also need Recharge users and manage plans.",
				DefaultRoles:   admin,
			},
		},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourcePlugin,
		LabelKey: "Plugins",
		Actions: []ActionDefinition{
			{
				Action:         ActionRead,
				LabelKey:       "View",
				DescriptionKey: "View installed task plugins, request processing instances and their settings.",
				DefaultRoles:   admin,
			},
			{
				Action:         ActionWrite,
				LabelKey:       "Edit",
				DescriptionKey: "Install, configure, test and remove task plugins, and change request processing.",
				DefaultRoles:   admin,
			},
		},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourceOps,
		LabelKey: "Operations",
		Actions: []ActionDefinition{
			{
				Action:         ActionRead,
				LabelKey:       "View",
				DescriptionKey: "View performance, system tasks, system information and upstream diagnostics in logs.",
				DefaultRoles:   admin,
			},
			{
				Action:         ActionWrite,
				LabelKey:       "Edit",
				DescriptionKey: "Run maintenance tasks and performance actions. Log cleanup also needs Recharge users and manage plans.",
				DefaultRoles:   admin,
			},
		},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourceModelAudit,
		LabelKey: "Model audit",
		Actions: []ActionDefinition{
			{
				Action:         ActionRead,
				LabelKey:       "View",
				DescriptionKey: "View model audit status, runs, references, settings and the private transparency log.",
				DefaultRoles:   admin,
			},
			{
				Action:         ActionWrite,
				LabelKey:       "Edit",
				DescriptionKey: "Run model audits and change their references, vendor keys, targets and settings.",
				DefaultRoles:   admin,
			},
		},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourcePaymentGateway,
		LabelKey: "Payment Gateway",
		Recharge: true,
		Actions: []ActionDefinition{
			{
				Action:         ActionRead,
				LabelKey:       "View",
				DescriptionKey: "View payment gateway settings. Secret keys are never shown.",
			},
			{
				Action:         ActionWrite,
				LabelKey:       "Edit",
				DescriptionKey: "Change payment gateway settings and keys, and confirm the payment compliance terms.",
			},
		},
	})
}
