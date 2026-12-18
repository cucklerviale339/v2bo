package aiops

type capabilityDomain string

const (
	domainPanel                capabilityDomain = "panel_status"
	domainUsers                capabilityDomain = "users"
	domainOrders               capabilityDomain = "orders"
	domainNodes                capabilityDomain = "nodes"
	domainEntries              capabilityDomain = "entries"
	domainTickets              capabilityDomain = "tickets"
	domainServers              capabilityDomain = "servers"
	domainKnowledge            capabilityDomain = "knowledge"
	domainPanelOperations      capabilityDomain = "panel_operations"
	domainPaymentConfiguration capabilityDomain = "payment_configuration"
)

type toolCapability struct {
	Domain     capabilityDomain
	ActionKind string
}

// This catalog is the capability boundary for panel tools. Adding a schema or
// handler alone cannot grant a new domain. SSH remains the authority of its
// configured remote account, not a filesystem sandbox enforced by this catalog.
var toolCapabilities = map[string]toolCapability{
	"propose_server_group":     {domainServers, "server_group_set"},
	"ssh_intakes_list":         {domainServers, ""},
	"knowledge_search":         {domainKnowledge, ""},
	"knowledge_get":            {domainKnowledge, ""},
	"knowledge_save":           {domainKnowledge, ""},
	"knowledge_create":         {domainKnowledge, ""},
	"panel_operations_list":    {domainPanelOperations, ""},
	"panel_operation_describe": {domainPanelOperations, ""},
	"panel_query":              {domainPanelOperations, ""},
	"panel_result_read":        {domainPanelOperations, ""},
	"propose_panel_operation":  {domainPanelOperations, "panel_operation"},
	"panel_status":             {domainPanel, ""},
	"user_lookup":              {domainUsers, ""},
	"user_detail":              {domainUsers, ""},
	"plans_list":               {domainUsers, ""},
	"groups_list":              {domainUsers, ""},
	"propose_user_update":      {domainUsers, "user_update"},
	"orders_list":              {domainOrders, ""},
	"nodes_list":               {domainNodes, ""},
	"node_detail":              {domainNodes, ""},
	"propose_node_change":      {domainNodes, "node_change"},
	"propose_node_update":      {domainNodes, "node_update"},
	"host_references":          {domainEntries, ""},
	"entry_coverage":           {domainEntries, ""},
	"entry_probe_targets":      {domainEntries, ""},
	"probes_list":              {domainEntries, ""},
	"entry_health_detail":      {domainEntries, ""},
	"entry_probe_result":       {domainEntries, ""},
	"entry_probe_run":          {domainEntries, "entry_probe_run"},
	"entry_health":             {domainEntries, ""},
	"backup_ips_list":          {domainEntries, ""},
	"tickets_list":             {domainTickets, ""},
	"tickets_list_global":      {domainTickets, ""},
	"ticket_get":               {domainTickets, ""},
	"ticket_message_get":       {domainTickets, ""},
	"ticket_settings":          {domainTickets, ""},
	"propose_ticket_update":    {domainTickets, "ticket_update"},
	"propose_ticket_settings":  {domainTickets, "ticket_settings"},
	"servers_list":             {domainServers, ""},
	"ssh_status":               {domainServers, "ssh_command"},
	"propose_ssh_command":      {domainServers, "ssh_command"},
	"ssh_server_register":      {domainServers, "server_register"},
}

var actionCapabilities = map[string]capabilityDomain{
	"entry_probe_run":  domainEntries,
	"server_group_set": domainServers,
	"panel_operation":  domainPanelOperations,
	"user_update":      domainUsers,
	"node_change":      domainNodes,
	"node_update":      domainNodes,
	"ticket_update":    domainTickets,
	"ticket_settings":  domainTickets,
	"ssh_command":      domainServers,
	"server_register":  domainServers,
}

func capabilityDomainAllowed(domain capabilityDomain) bool {
	switch domain {
	case domainPanel, domainUsers, domainOrders, domainNodes, domainEntries, domainTickets, domainServers, domainPanelOperations, domainKnowledge:
		return true
	case domainPaymentConfiguration:
		return false
	default:
		return false
	}
}

func toolCapabilityAllowed(name string) bool {
	capability, exists := toolCapabilities[name]
	if !exists || !capabilityDomainAllowed(capability.Domain) {
		return false
	}
	return capability.ActionKind == "" || (actionCapabilities[capability.ActionKind] == capability.Domain && actionCapabilityAllowed(capability.ActionKind))
}

func actionCapabilityAllowed(kind string) bool {
	domain, exists := actionCapabilities[kind]
	return exists && capabilityDomainAllowed(domain)
}

func permittedToolDefinitions(definitions []ToolDefinition) []ToolDefinition {
	out := make([]ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		if toolCapabilityAllowed(definition.Function.Name) {
			out = append(out, definition)
		}
	}
	return out
}
