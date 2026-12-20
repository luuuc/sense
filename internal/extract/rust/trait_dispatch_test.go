package rust

import "testing"

// A receiver declared as a trait - `impl Trait`, or a generic bounded by one -
// binds the trait's method, which query-time dispatch fans out to every impl.
func TestTraitDeclaredReceivers(t *testing.T) {
	r := parse(t, `
fn by_impl(repo: impl OrderRepo) {
    repo.find();
}

fn by_bound<R: OrderRepo + Send>(repo: &R, shared: Arc<R>) {
    repo.find();
    shared.insert();
}

fn by_where<M>(mailer: M)
where
    M: Mailer + Clone,
{
    mailer.send();
}

fn unbounded<T>(value: T) {
    value.run();
}
`)
	findCall(t, r, "by_impl", "OrderRepo::find")
	findCall(t, r, "by_bound", "OrderRepo::find")
	findCall(t, r, "by_bound", "OrderRepo::insert")
	findCall(t, r, "by_where", "Mailer::send")
	// A type parameter with no bound names no trait: the surface text stays.
	findCall(t, r, "unbounded", "value.run")
}

func TestImplLevelBoundTypesMethodParams(t *testing.T) {
	r := parse(t, `
impl<R: OrderRepo> Service<R> {
    fn place(&self, repo: &R) {
        repo.insert();
    }
}
`)
	findCall(t, r, "Service::place", "OrderRepo::insert")
}

// `impl shapes::Draw for C` keeps the trait's path, so the inherits edge and
// self-call resolution reach the trait declared in that module, not any
// same-named trait elsewhere. crate::/self::/super:: prefixes say where the
// path starts, not what it names, and are dropped.
func TestImplOfPathQualifiedTraitKeepsItsPath(t *testing.T) {
	r := parse(t, `
mod shapes {
    pub trait Draw {
        fn draw(&self);
    }
}

struct Circle;

impl shapes::Draw for Circle {
    fn draw(&self) {}
}

impl Circle {
    fn render(&self) {
        self.draw();
    }
}

struct Square;

impl crate::shapes::Draw for Square {
    fn draw(&self) {}
}

fn paint(d: &dyn shapes::Draw) {
    d.draw();
}
`)
	for _, src := range []string{"Circle", "Square"} {
		if findEdge(r, src, "shapes::Draw", "inherits") == nil {
			t.Errorf("%s should inherit shapes::Draw; edges: %+v", src, r.edges)
		}
	}
	findCall(t, r, "Circle::render", "shapes::Draw::draw")
	findCall(t, r, "paint", "shapes::Draw::draw")
}

// One method's `where` bound is its own: a sibling method's same-named type
// parameter is not typed by it.
func TestWhereBoundStaysOnItsMethod(t *testing.T) {
	r := parse(t, `
impl Service {
    fn notify<M>(&self, m: M) where M: Mailer {
        m.send();
    }
    fn other<M>(&self, m: M) {
        m.send();
    }
}
`)
	findCall(t, r, "Service::notify", "Mailer::send")
	if findEdge(r, "Service::other", "Mailer::send", "calls") != nil {
		t.Error("notify's where bound leaked into other")
	}
}

func TestImplWhereClauseTypesMethodParams(t *testing.T) {
	r := parse(t, `
impl<R> Service<R>
where
    R: OrderRepo + Send,
{
    fn place(&self, repo: Arc<R>) {
        repo.insert();
    }
}
`)
	findCall(t, r, "Service::place", "OrderRepo::insert")
}
