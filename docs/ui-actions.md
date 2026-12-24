# Actions of the web interface

Every call of the interface that changes something, removes it, changes who may do what, reveals a Secret value or starts
something, with what stands between a click and the call, and the screen test that fails if the call happens without being
asked. `frontend/src/lib/uiActions.test.ts` fails when a function of `frontend/src/lib/api` that writes is missing from
this file, or when a test named here does not mention it.

"Typed X" means the person has to type X before the button works; "Dialog" is a confirmation dialog with Cancel;
"Button" means one click, with no further question. Tests are in `frontend/src/tests/`.

## Delete and remove

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `deleteDeployment` | delete a Deployment, one or several | Dialog; bulk: typed number | `deletes.test.tsx`, `helm.test.tsx`, `workloads.test.tsx`, `deploymentRestart.test.tsx` |
| `deleteStatefulSet` | delete a StatefulSet | Dialog; bulk: typed number | `workloads.test.tsx`, `helm.test.tsx` |
| `deleteDaemonSet` | delete a DaemonSet | Dialog; bulk: typed number | `workloads.test.tsx` |
| `deleteJob` | delete a Job | Dialog; bulk: typed number | `workloads.test.tsx` |
| `deleteService` | delete Services | Typed number | `workloads.test.tsx` |
| `deleteIngress` | delete Ingresses | Typed number | `workloads.test.tsx` |
| `deletePod` | delete or restart a Pod | Dialog; bulk: typed number | `workloads.test.tsx` |
| `deleteNamespace` | delete a namespace | Typed name | `workloads.test.tsx` |
| `deletePVC` | delete a volume claim | Typed name; in an instance's delete, ticked by name | `deletes.test.tsx`, `helm.test.tsx` |
| `deleteSecret` | delete a Secret | Typed name | `deletes.test.tsx` |
| `deleteNode` | delete a Node object | Typed name | `nodes.test.tsx` |
| `uninstallRelease` | uninstall a Helm release, the metrics or the logs stack | Typed name or phrase | `helm.test.tsx` |
| `removeCluster` | forget a cluster | Dialog | `admin.test.tsx` |
| `removeGitSource` | remove a git source | Dialog | `gitops.test.tsx` |
| `deleteBackup` | delete a backup Job, schedule or snapshot | Button | `admin.test.tsx` |
| `logout` | sign out | Button in the user menu | `setup.test.tsx` |

## Rights and sign-in

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `createBinding` | give a role | Button; cluster-wide: typed role name | `rbac.test.tsx` |
| `deleteRoleBinding` | remove a RoleBinding | Typed name | `rbac.test.tsx` |
| `deleteClusterRoleBinding` | remove a ClusterRoleBinding | Typed name | `rbac.test.tsx` |
| `saveGroupRoles` | save which groups get which role | Button | `rbac.test.tsx` |
| `setupKeycloak` | set up sign-in through Keycloak | Form button, the administrator's password typed | `setup.test.tsx`, `admin.test.tsx` |
| `setKeycloakTokenLogin` | allow or forbid sign-in with a token | Button (a checkbox) | `admin.test.tsx` |
| `disableKeycloak` | turn Keycloak sign-in off | Typed word | `admin.test.tsx` |
| `applyKeycloakLoginTheme` | change the look of Keycloak's sign-in page | Button, the administrator's password typed | `setup.test.tsx` |
| `revokeSession` | end a session | Dialog | `sessions.test.tsx` |
| `rotateClusterCredentials` | replace a cluster's token | Dialog with the new token | `admin.test.tsx` |

## Secret values

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `revealSecretKey` | show a Secret value, or use a generated password | Button | `secretReveal.test.tsx`, `setup.test.tsx` |

## Starting, changing and creating

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `restartDeployment` | restart a rollout | Dialog; bulk: typed number | `deploymentRestart.test.tsx`, `workloads.test.tsx`, `deletes.test.tsx` |
| `rollbackDeployment` | roll a Deployment back | Dialog | `workloads.test.tsx` |
| `scaleDeployment` | scale a Deployment | Dialog, then Apply | `workloads.test.tsx` |
| `scaleStatefulSet` | scale a StatefulSet | Dialog, then Apply | `workloads.test.tsx` |
| `pauseDeploymentRollout` | pause a rollout | Button | `workloads.test.tsx` |
| `resumeDeploymentRollout` | resume a rollout | Button | `workloads.test.tsx` |
| `cordonNode` | cordon a node | Dialog | `nodes.test.tsx` |
| `uncordonNode` | uncordon a node | Button | `nodes.test.tsx` |
| `drainNode` | drain a node | Typed name, and a tick for each kind of pod at risk | `nodes.test.tsx` |
| `setNodeLabels` | change node labels | Dialog, then Save | `nodes.test.tsx` |
| `setNodeTaints` | change node taints | Dialog, then Save | `nodes.test.tsx` |
| `startProvision` | add a node over SSH | Host key confirmed | `provision.test.tsx` |
| `startClusterSsh` | create or import a cluster over SSH | Host key confirmed | `provision.test.tsx` |
| `startReset` | reset a server over SSH | Host key confirmed and typed address | `provision.test.tsx` |
| `fetchHostKey` | ask a server for its SSH host key | Button (no login is sent) | `provision.test.tsx` |
| `fetchClusterHostKey` | the same, for a cluster | Button (no login is sent) | `provision.test.tsx` |
| `fetchNodeHostKey` | the same, for the node terminal | Button (no login is sent) | `nodeTerminal.test.tsx` |
| `measurePVC` | measure a volume claim (runs `du` in a pod) | Button | `measure.test.tsx` |
| `startInstallJob` | install a chart, a stack or an exporter | Button after the preflight | `helm.test.tsx`, `install.test.tsx` |
| `cancelInstallJob` | cancel an install and roll it back | Button | `helm.test.tsx` |
| `installChart` | install a chart directly | not used by any screen | none |
| `upgradeRelease` | upgrade a release | Dialog, then Upgrade | `helm.test.tsx`, `install.test.tsx` |
| `rollbackRelease` | roll a release back | Dialog with a picked revision | `helm.test.tsx` |
| `createResource` | create objects (YAML editor, image install, publish a Service, Keycloak install) | Review dialog in the editor; a button on the forms | `yaml.test.tsx`, `install.test.tsx`, `setup.test.tsx` |
| `updateResource` | change an object (YAML editor, theme mount) | Review dialog with the diff in the editor | `yaml.test.tsx`, `install.test.tsx` |
| `setGitOpsMode` | switch the GitOps mode | Button | `gitops.test.tsx` |
| `addGitSource` | add a git source | Dialog, then its button | `gitops.test.tsx` |
| `syncGitSource` | sync a source now | Button | `gitops.test.tsx` |
| `syncArgoApplication` | sync an Argo CD application | Button | `gitops.test.tsx` |
| `createBackup` | back up an instance | Button | `admin.test.tsx` |
| `restoreDump` | load a dump into an instance | Typed name | `admin.test.tsx` |
| `restoreSnapshot` | restore a snapshot to a new claim | The new claim's name asked | `admin.test.tsx` |
| `upgradeInstance` | change an instance's version | Typed name; a tick for a major change | `admin.test.tsx` |
| `addCluster` | add a cluster by token | Form button | `admin.test.tsx` |
| `importKubeconfig` | add a cluster from a kubeconfig | Check, then Add | `admin.test.tsx` |
| `addDiscoveredCluster` | add a discovered cluster | Its own step | `setup.test.tsx` |
| `setClusterType` | correct a cluster's type | A select | `admin.test.tsx` |

## Calls that send data but change nothing

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `loginWithToken` | sign in | Form button | none |
| `previewKubeconfig` | read a pasted kubeconfig | Button | `admin.test.tsx` |
| `preflightInstall` | ask what an install would need | On the install page | none |
| `installManifest` | render an install as YAML | A download | none |
| `dryRunResource` | dry-run an edit | Review button | `yaml.test.tsx` |
| `checkAccess` | ask whether someone may do something | Button | none |

## Actions that are not one function of `lib/api`

| Action | Where | Confirmation | Test |
| --- | --- | --- | --- |
| a shell in a pod | the pod page's Terminal tab | opening the tab | `workloads.test.tsx` (the tab is not open by itself) |
| a shell on a node | Node terminal | host key confirmed, login typed | `nodeTerminal.test.tsx` |
| open a port of a pod | Forward port | Button | `workloads.test.tsx` |
| add or change a key of a Secret | Secrets page | Dialog, then Save | `setup.test.tsx` |
| create a project, add or remove members | Projects | Add: a button; "Remove access": Button | `setup.test.tsx`, `rbac.test.tsx` |
| save a dashboard, add it to Grafana (writes a ConfigMap) | Dashboards | Button | none |

## Without a second question today

`uncordonNode`, `pauseDeploymentRollout`, `resumeDeploymentRollout`, `deleteBackup`, `setGitOpsMode`, `syncGitSource`,
`syncArgoApplication`, `saveGroupRoles`, `setKeycloakTokenLogin` and a project's "Remove access" act on one click. Whether
any of them should ask first is the owner's decision; the tests only hold that nothing happens without the click.
