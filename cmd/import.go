package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/teamscolah/kobo-operator/internal/importer"
)

const importUsage = `Usage: kobo-operator import --release NAME [flags]

Reads a kobo-helm-chart release and prints an equivalent KoboToolbox. It copies the release's
keys and database URLs into new Secrets first, so they survive helm uninstall. Secret values are
never printed. Nothing else in the cluster changes.
`

func runImport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, importUsage)
		fs.PrintDefaults()
	}
	release := fs.String("release", "", "Helm release to import (required)")
	namespace := fs.String("namespace", "", "namespace of the release (default: the kubeconfig context's)")
	fs.StringVar(namespace, "n", "", "shorthand for --namespace")
	name := fs.String("name", "", "name of the KoboToolbox (default: the release name)")
	kubeconfig := fs.String("kubeconfig", "", "path to a kubeconfig (default: $KUBECONFIG or ~/.kube/config)")
	kubeContext := fs.String("context", "", "kubeconfig context to use")
	dryRun := fs.Bool("dry-run", false, "print the KoboToolbox and the objects it would create, without creating them")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *release == "" {
		fs.Usage()
		return 2
	}
	if *name == "" {
		*name = *release
	}

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = *kubeconfig
	overrides := &clientcmd.ConfigOverrides{CurrentContext: *kubeContext}
	cfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)
	if *namespace == "" {
		ns, _, err := cfg.Namespace()
		if err != nil {
			return fail(stderr, err)
		}
		*namespace = ns
	}
	rest, err := cfg.ClientConfig()
	if err != nil {
		return fail(stderr, err)
	}
	c, err := client.New(rest, client.Options{Scheme: scheme})
	if err != nil {
		return fail(stderr, err)
	}

	ctx := context.Background()
	rel, live, err := importer.Gather(ctx, c, *namespace, *release)
	if err != nil {
		return fail(stderr, err)
	}
	plan, err := importer.Build(*name, *namespace, rel, live)
	if err != nil {
		return fail(stderr, err)
	}
	if !*dryRun {
		if err := importer.Apply(ctx, c, plan); err != nil {
			return fail(stderr, err)
		}
	}
	out, err := yaml.Marshal(plan.KoboToolbox)
	if err != nil {
		return fail(stderr, err)
	}
	_, _ = stdout.Write(out)
	report(stderr, rel, plan, *dryRun)
	return 0
}

func report(w io.Writer, rel *importer.Release, plan *importer.Plan, dryRun bool) {
	verb := "Created or found"
	if dryRun {
		verb = "Would create"
	}
	_, _ = fmt.Fprintf(w, "Imported release %s revision %d (chart %s).\n%s:\n",
		rel.Name, rel.Revision, rel.ChartVersion, verb)
	for _, s := range plan.Secrets {
		_, _ = fmt.Fprintf(w, "  Secret %s\n", s.Name)
	}
	for _, cm := range plan.ConfigMaps {
		_, _ = fmt.Fprintf(w, "  ConfigMap %s\n", cm.Name)
	}
	for _, s := range plan.Warnings {
		_, _ = fmt.Fprintf(w, "warning: %s\n", s)
	}
	for _, s := range plan.Steps {
		_, _ = fmt.Fprintf(w, "to do: %s\n", s)
	}
}

func fail(w io.Writer, err error) int {
	_, _ = fmt.Fprintf(w, "import: %v\n", err)
	return 1
}
