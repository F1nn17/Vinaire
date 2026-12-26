# Actions of the web interface

Every call of the interface that changes something, removes it, changes who may do what, reveals a Secret value or starts
something, with what stands between a click and the call, and the screen test that fails if the call happens without being
asked. `frontend/src/lib/uiActions.test.ts` fails when a function of `frontend/src/lib/api` that writes is missing from
this file, or when a test named here does not mention it.

"Typed X" means the person has to type X before the button works; "Dialog" is a confirmation dialog with Cancel;
"Button" means one click, with no further question. Tests are in `frontend/src/`.

## Delete and remove

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `deleteDeployment` | delete a Deployment, one or several | Dialog; bulk: typed number | `tests/deletes.test.tsx`, `tests/helm.test.tsx`, `tests/workloads.test.tsx`, `tests/deploymentRestart.test.tsx` |
| `deleteStatefulSet` | delete a StatefulSet | Dialog; bulk: typed number; if volume claims would be deleted, a second Dialog | `tests/workloads.test.tsx`, `tests/helm.test.tsx` |
| `deleteDaemonSet` | delete a DaemonSet | Dialog; bulk: typed number | `tests/workloads.test.tsx` |
| `deleteJob` | delete a Job | Dialog; bulk: typed number | `tests/workloads.test.tsx` |
| `deleteService` | delete Services | Typed number | `tests/workloads.test.tsx` |
| `deleteIngress` | delete Ingresses | Typed number | `tests/workloads.test.tsx` |
| `deletePod` | delete or restart a Pod | Dialog; bulk: typed number | `tests/workloads.test.tsx` |
| `deleteNamespace` | delete a namespace | Typed name | `tests/workloads.test.tsx` |
| `deletePVC` | delete a volume claim | Typed name; in an instance's delete, ticked by name | `tests/deletes.test.tsx`, `tests/helm.test.tsx` |
| `deleteSecret` | delete a Secret | Typed name | `tests/deletes.test.tsx` |
| `deleteNode` | delete a Node object | Typed name | `tests/nodes.test.tsx` |
| `uninstallRelease` | uninstall a Helm release, the metrics or the logs stack | Typed name or phrase; if volume claims would be deleted, a second Dialog | `tests/helm.test.tsx` |
| `removeCluster` | forget a cluster | Dialog | `tests/admin.test.tsx` |
| `removeGitSource` | remove a git source | Dialog | `tests/gitops.test.tsx` |
| `deleteBackup` | delete a backup Job, schedule or snapshot | Snapshot: typed name; schedule or Job: Dialog | `tests/admin.test.tsx` |
| `logout` | sign out | Button in the user menu | `tests/setup.test.tsx` |

## Rights and sign-in

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `createBinding` | give a role | Button; cluster-wide: typed role name | `tests/rbac.test.tsx` |
| `deleteRoleBinding` | remove a RoleBinding | Typed name | `tests/rbac.test.tsx` |
| `deleteClusterRoleBinding` | remove a ClusterRoleBinding | Typed name | `tests/rbac.test.tsx` |
| `saveGroupRoles` | save which groups get which role | Dialog | `tests/rbac.test.tsx` |
| `setupKeycloak` | set up sign-in through Keycloak | Form button, the administrator's password typed | `tests/setup.test.tsx`, `tests/admin.test.tsx` |
| `setKeycloakTokenLogin` | allow or forbid sign-in with a token | A checkbox, then a Dialog | `tests/admin.test.tsx` |
| `disableKeycloak` | turn Keycloak sign-in off | Typed word | `tests/admin.test.tsx` |
| `applyKeycloakLoginTheme` | change the look of Keycloak's sign-in page | Button, the administrator's password typed | `tests/setup.test.tsx` |
| `revokeSession` | end a session | Dialog | `tests/sessions.test.tsx` |
| `rotateClusterCredentials` | replace a cluster's token | Dialog with the new token | `tests/admin.test.tsx` |

## Secret values

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `revealSecretKey` | show a Secret value, or use a generated password | Button | `tests/secretReveal.test.tsx`, `tests/setup.test.tsx` |

## Starting, changing and creating

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `restartDeployment` | restart a rollout | Dialog; bulk: typed number | `tests/deploymentRestart.test.tsx`, `tests/workloads.test.tsx`, `tests/deletes.test.tsx` |
| `rollbackDeployment` | roll a Deployment back | Dialog | `tests/workloads.test.tsx` |
| `scaleDeployment` | scale a Deployment | Scale button: Dialog, then Apply. Arrows by the ring of pods: no question, the clicks of one second make one call; reaching 0: Dialog; off with an autoscaler | `tests/workloads.test.tsx`, `tests/podScaler.test.tsx` |
| `scaleStatefulSet` | scale a StatefulSet | Scale button: Dialog, then Apply; a reduction that would delete volume claims (`whenScaled: Delete`): a second Dialog that says so. Arrows by the ring of pods: no question, the clicks of one second make one call; reaching 0, or any removal when `whenScaled: Delete` would delete volume claims: Dialog; off with an autoscaler | `tests/workloads.test.tsx`, `tests/podScaler.test.tsx` |
| `pauseDeploymentRollout` | pause a rollout | Button | `tests/workloads.test.tsx` |
| `resumeDeploymentRollout` | resume a rollout | Button | `tests/workloads.test.tsx` |
| `cordonNode` | cordon a node | Dialog | `tests/nodes.test.tsx` |
| `uncordonNode` | uncordon a node | Button | `tests/nodes.test.tsx` |
| `drainNode` | drain a node | Typed name, and a tick for each kind of pod at risk | `tests/nodes.test.tsx` |
| `setNodeLabels` | change node labels | Dialog, then Save | `tests/nodes.test.tsx` |
| `setNodeTaints` | change node taints | Dialog, then Save | `tests/nodes.test.tsx` |
| `startProvision` | add a node over SSH | Host key confirmed | `tests/provision.test.tsx` |
| `startClusterSsh` | create or import a cluster over SSH | Host key confirmed | `tests/provision.test.tsx` |
| `startReset` | reset a server over SSH | Host key confirmed and typed address | `tests/provision.test.tsx` |
| `fetchHostKey` | ask a server for its SSH host key | Button (no login is sent) | `tests/provision.test.tsx` |
| `fetchClusterHostKey` | the same, for a cluster | Button (no login is sent) | `tests/provision.test.tsx` |
| `fetchNodeHostKey` | the same, for the node terminal | Button (no login is sent) | `tests/nodeTerminal.test.tsx` |
| `measurePVC` | measure a volume claim (runs `du` in a pod) | Button | `tests/measure.test.tsx` |
| `startInstallJob` | install a chart, a stack or an exporter | Button after the preflight | `tests/helm.test.tsx`, `tests/install.test.tsx` |
| `cancelInstallJob` | cancel an install and roll it back | Button | `tests/helm.test.tsx` |
| `installChart` | install a chart directly | not used by any screen | none |
| `upgradeRelease` | upgrade a release | Dialog, then Upgrade; if volume claims would be deleted, a second Dialog | `tests/helm.test.tsx`, `tests/install.test.tsx` |
| `rollbackRelease` | roll a release back | Dialog with a picked revision; if volume claims would be deleted, a second Dialog | `tests/helm.test.tsx` |
| `createResource` | create objects (YAML editor, image install, publish a Service, Keycloak install) | Review dialog in the editor; a button on the forms | `tests/yaml.test.tsx`, `tests/install.test.tsx`, `tests/setup.test.tsx` |
| `updateResource` | change an object (YAML editor, theme mount) | Review dialog with the diff in the editor | `tests/yaml.test.tsx`, `tests/install.test.tsx` |
| `setGitOpsMode` | switch the GitOps mode | Button | `tests/gitops.test.tsx` |
| `addGitSource` | add a git source | Dialog, then its button | `tests/gitops.test.tsx` |
| `syncGitSource` | sync a source now | Button; if volume claims would be deleted, a Dialog | `tests/gitops.test.tsx` |
| `syncArgoApplication` | sync an Argo CD application | Button; if volume claims may be deleted, a Dialog | `tests/gitops.test.tsx` |
| `createBackup` | back up an instance | Button | `tests/admin.test.tsx` |
| `restoreDump` | load a dump into an instance | Typed name | `tests/admin.test.tsx` |
| `restoreSnapshot` | restore a snapshot to a new claim | The new claim's name asked | `tests/admin.test.tsx` |
| `upgradeInstance` | change an instance's version | Typed name; a tick for a major change | `tests/admin.test.tsx` |
| `addCluster` | add a cluster by token | Form button | `tests/admin.test.tsx` |
| `importKubeconfig` | add a cluster from a kubeconfig | Check, then Add | `tests/admin.test.tsx` |
| `addDiscoveredCluster` | add a discovered cluster | Its own step | `tests/setup.test.tsx` |
| `setClusterType` | correct a cluster's type | A select | `tests/admin.test.tsx` |

## Calls that send data but change nothing

| Function | What the person does | Confirmation | Test |
| --- | --- | --- | --- |
| `loginWithToken` | sign in | Form button | none |
| `previewKubeconfig` | read a pasted kubeconfig | Button | `tests/admin.test.tsx` |
| `preflightInstall` | ask what an install would need | On the install page | none |
| `installManifest` | render an install as YAML | A download | none |
| `dryRunResource` | dry-run an edit | Review button | `tests/yaml.test.tsx` |
| `checkAccess` | ask whether someone may do something | Button | none |

## Actions that are not one function of `lib/api`

| Action | Where | Confirmation | Test |
| --- | --- | --- | --- |
| a shell in a pod | the pod page's Terminal tab | opening the tab | `tests/workloads.test.tsx` (the tab is not open by itself) |
| a shell on a node | Node terminal | host key confirmed, login typed | `tests/nodeTerminal.test.tsx` |
| open a port of a pod | Forward port | Button | `tests/workloads.test.tsx` |
| `openPortForward` | open a port on the app's own host (only with `PORTFORWARD_DOMAIN`): issues a single-use code, changes nothing in the cluster | Button | `tests/workloads.test.tsx` |
| add or change a key of a Secret | Secrets page | Dialog, then Save | `tests/setup.test.tsx` |
| create a project, add or remove members | Projects | Add: a button; "Remove access": Dialog | `tests/setup.test.tsx`, `tests/rbac.test.tsx` |
| save a dashboard, add it to Grafana (writes a ConfigMap) | Dashboards | Button | none |

## Without a second question today

`uncordonNode`, `pauseDeploymentRollout`, `resumeDeploymentRollout`, `setGitOpsMode`, `syncGitSource` and
`syncArgoApplication` act on one click (unless the server says volume claims are or may be deleted, as it does for any
delete, uninstall, scale or update that would), and so do the arrows of the ring of pods (`scaleDeployment` and
`scaleStatefulSet`, except to 0, and except a StatefulSet whose removed pods' volume claims would be deleted; owner's
decision of 2026-12-25). Whether any of them should ask first is the owner's decision; the tests only hold
that nothing happens without the click.
