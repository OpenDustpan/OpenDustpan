package main

import "opendustpan.org/opendustpan/internal/cli"

func registryCommands() cli.Table {
	return cli.Table{
		cli.RegistryCommand("release list", "listRegistryReleases", "List releases in a namespace."),
		cli.RegistryCommand("release show", "showRegistryRelease", "Show the checksums and signing key of a release."),
		cli.RegistryCommand("keys list", "listRegistryKeys", "List trusted signing keys."),
		cli.RegistryCommand("release deprecate", "deprecateRegistryRelease", "Warn users of a version."),
		cli.RegistryCommand(
			"release yank",
			"yankRegistryRelease",
			"Remove a version from the index and keep downloads.",
		),
		cli.RegistryCommand("release revoke", "revokeRegistryRelease", "Block downloads of a version."),
		cli.RegistryPluginInstallCommand(),
	}
}
