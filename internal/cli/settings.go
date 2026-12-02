package cli

var settingsCommands = []command{
	{name: "settings scm get", description: "Read active and saved source-control settings.", method: "GET", path: "/settings/scm"},
	{name: "settings scm set", description: "Replace saved source-control settings for the next server start. Requires --input.", method: "PUT", path: "/settings/scm", inputRequired: true,
		example: "pmc settings scm set --input scm.json --json"},
	{name: "settings scm clear", description: "Remove saved source-control settings and restore environment settings on the next server start.", method: "DELETE", path: "/settings/scm"},
	{name: "settings scm test", description: "Check draft GitLab CLI and Gerrit SSH connections. Requires --input. Read each source's status in the response.", method: "POST", path: "/settings/scm/test", inputRequired: true,
		example: "pmc settings scm test --input scm.json --json"},
	{name: "settings feishu get", description: "Read active and saved Feishu settings with credential presence.", method: "GET", path: "/settings/feishu"},
	{name: "settings feishu set", description: "Save Feishu settings for the next server start. Requires --input containing enabled and any updated credentials.", method: "PUT", path: "/settings/feishu", inputRequired: true,
		example: "pmc settings feishu set --input - --json < private-feishu-settings.json"},
	{name: "settings feishu clear", description: "Remove saved Feishu settings and restore environment settings on the next server start.", method: "DELETE", path: "/settings/feishu"},
	{name: "settings feishu test", description: "Check saved Feishu credentials. Optional --input supplies draft settings for the check.", method: "POST", path: "/settings/feishu/test", input: true,
		example: "pmc settings feishu test --input - --json < private-feishu-settings.json"},
	{name: "runtime concurrency get", description: "Read the active work, urgent, and Manager slot limits and their revision.", method: "GET", path: "/runtime/concurrency"},
	{name: "runtime concurrency update", description: "Set work and urgent slot limits using the revision from the last read. Manager slots follow the server environment.", method: "PATCH", path: "/runtime/concurrency", input: true,
		options: []option{number("work", "Work slots (1–100)"), number("urgent", "Urgent slots (0–50)"), number("revision", "Expected revision from runtime concurrency get")},
		example: "pmc runtime concurrency update --work 12 --urgent 2 --revision 0 --json"},
}
