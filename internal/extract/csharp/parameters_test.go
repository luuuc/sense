package csharp

import (
	"testing"

	"github.com/luuuc/sense/internal/extract"
	"github.com/luuuc/sense/internal/model"
)

// A parameter's written type witnesses its receiver, the way a field's does:
// method, constructor, lambda and local-function parameters alike. This is
// what binds a minimal-API route's lambda (`(LeaseHandler handler) =>
// handler.GetHistory()`) to the handler it names instead of any GetHistory.
func TestTypedParametersTypeTheirReceivers(t *testing.T) {
	em := mustRun(t, `
public static class LeaseEndpoints
{
    private static IAudit audit;

    public static void Map(RouteGroupBuilder group, IAudit audit)
    {
        group.MapGet("history", (LeaseHandler handler, ClaimsPrincipal user) => handler.GetHistory(user));
        group.MapPost("revoke", async (Guid id, LeaseHandler handler) => { await handler.Revoke(id); });
        audit.Record();
        int Local(IClock clock) => clock.Tick();
    }
}

public class Svc
{
    public Svc(IRepo repo) { repo.Load(); }
}
`)
	for _, target := range []string{"RouteGroupBuilder.MapGet", "LeaseHandler.GetHistory", "LeaseHandler.Revoke",
		"IAudit.Record", "IClock.Tick"} {
		if got := em.edge(t, model.EdgeCalls, "LeaseEndpoints.Map", target).Confidence; got != extract.ConfidenceStatic {
			t.Errorf("%s confidence = %v, want %v", target, got, extract.ConfidenceStatic)
		}
	}
	em.edge(t, model.EdgeCalls, "Svc.Svc", "IRepo.Load")
}

// A parameter is only a witness inside the body it belongs to: a lambda's
// parameter does not type a same-named receiver after the lambda, and an
// implicitly typed lambda parameter (`x => x.Run()`) witnesses nothing.
func TestParameterTypesStayInTheirOwnScope(t *testing.T) {
	em := mustRun(t, `
public class Jobs
{
    public void Run(IQueue queue)
    {
        queue.Each((IJob job) => job.Start());
        queue.Each(job => job.Stop());
        job.Finish();
    }
}
`)
	em.edge(t, model.EdgeCalls, "Jobs.Run", "IQueue.Each")
	em.edge(t, model.EdgeCalls, "Jobs.Run", "IJob.Start")
	if got := em.edge(t, model.EdgeCalls, "Jobs.Run", "job.Stop").Confidence; got != extract.ConfidenceNameCollision {
		t.Errorf("implicit lambda parameter: confidence = %v, want %v", got, extract.ConfidenceNameCollision)
	}
	em.edge(t, model.EdgeCalls, "Jobs.Run", "job.Finish")
}

// A parameter hides the field it shares a name with, typed or not: inside
// these bodies `audit` is not the IAudit field, so its calls carry no type.
func TestParametersHideSameNamedFields(t *testing.T) {
	em := mustRun(t, `
public class Report
{
    private IAudit audit;

    public void Count(int audit) { audit.Record(); }
    public void Each(IList items) { items.ForAll(audit => audit.Flush()); }
    public void Pair(IList items) { items.Zip((audit, i) => audit.Mark()); }
    public void Keep() { audit.Close(); }
    public void Later() { Defer(delegate { audit.Open(); }); }
}
`)
	em.edge(t, model.EdgeCalls, "Report.Later", "IAudit.Open") // `delegate { }` declares nothing
	em.noEdge(t, model.EdgeCalls, "Report.Count", "IAudit.Record")
	em.edge(t, model.EdgeCalls, "Report.Count", "audit.Record")
	em.noEdge(t, model.EdgeCalls, "Report.Each", "IAudit.Flush")
	em.edge(t, model.EdgeCalls, "Report.Each", "audit.Flush")
	em.noEdge(t, model.EdgeCalls, "Report.Pair", "IAudit.Mark") // `(audit, i) =>` hides without typing
	em.edge(t, model.EdgeCalls, "Report.Pair", "audit.Mark")
	em.edge(t, model.EdgeCalls, "Report.Keep", "IAudit.Close")
}
