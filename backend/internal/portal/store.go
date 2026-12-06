package portal

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

type store struct{ db *pgxpool.Pool }

func (s store) migrate(ctx context.Context) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(73100601);
		CREATE TABLE IF NOT EXISTS portal_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	for _, file := range files {
		var applied bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM portal_migrations WHERE name=$1)", file.Name()).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := migrations.ReadFile("migrations/" + file.Name())
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("%s: %w", file.Name(), err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO portal_migrations(name) VALUES($1)", file.Name()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

const userColumns = "id,issuer,subject,name,last_role,last_seen,max_vms,max_vcpu,max_memory,max_disk"

type scanner interface{ Scan(...any) error }

func scanUser(row scanner) (User, error) {
	var u User
	err := row.Scan(userFields(&u)...)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errNotFound
	}
	return u, err
}

func userFields(u *User) []any {
	q := &u.Quota.Limit
	return []any{&u.ID, &u.Issuer, &u.Subject, &u.Name, &u.Role, &u.LastSeen, &q.VMs, &q.VCPU, &q.MemoryMiB, &q.DiskBytes}
}

func (s store) resolve(ctx context.Context, who identity) (actor, error) {
	a := actor{identity: who}
	err := s.db.QueryRow(ctx, `INSERT INTO portal_users(issuer,subject,name,last_role)
		VALUES($1,$2,$3,$4)
		ON CONFLICT(issuer,subject) DO UPDATE SET name=$3,last_role=$4,last_seen=now()
		RETURNING id`, who.Issuer, who.Subject, who.Name, who.Role).Scan(&a.ID)
	return a, err
}

type queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func usage(ctx context.Context, db queryer, owner int64, quota *Quota) error {
	u, r := &quota.Used, &quota.Reserved
	err := db.QueryRow(ctx, `SELECT v.*,o.* FROM (
		SELECT count(*),coalesce(sum(vcpu),0),coalesce(sum(memory),0),coalesce(sum(disk),0)
		FROM portal_vms WHERE owner_id=$1 AND state='active'
		) v CROSS JOIN (
		SELECT coalesce(sum(reserve_vms),0),coalesce(sum(reserve_vcpu),0),
		coalesce(sum(reserve_memory),0),coalesce(sum(reserve_disk),0)
		FROM portal_operations WHERE owner_id=$1 AND state NOT IN ('succeeded','failed')
		) o`, owner).Scan(&u.VMs, &u.VCPU, &u.MemoryMiB, &u.DiskBytes, &r.VMs, &r.VCPU, &r.MemoryMiB, &r.DiskBytes)
	quota.Remaining = quota.Limit.remaining(u.add(*r))
	return err
}

func (s store) user(ctx context.Context, id int64) (User, error) {
	u, err := scanUser(s.db.QueryRow(ctx, "SELECT "+userColumns+" FROM portal_users WHERE id=$1", id))
	if err == nil {
		err = usage(ctx, s.db, id, &u.Quota)
	}
	return u, err
}

func (s store) users(ctx context.Context) ([]User, error) {
	rows, err := s.db.Query(ctx, `SELECT `+userColumns+`,
		coalesce(v.vms,0),coalesce(v.vcpu,0),coalesce(v.memory,0),coalesce(v.disk,0),
		coalesce(o.vms,0),coalesce(o.vcpu,0),coalesce(o.memory,0),coalesce(o.disk,0)
		FROM portal_users u
		LEFT JOIN (
			SELECT owner_id,count(*) AS vms,sum(vcpu) AS vcpu,sum(memory) AS memory,sum(disk) AS disk
			FROM portal_vms WHERE state='active' GROUP BY owner_id
		) v ON v.owner_id=u.id
		LEFT JOIN (
			SELECT owner_id,sum(reserve_vms) AS vms,sum(reserve_vcpu) AS vcpu,
				sum(reserve_memory) AS memory,sum(reserve_disk) AS disk
			FROM portal_operations WHERE state NOT IN ('succeeded','failed') GROUP BY owner_id
		) o ON o.owner_id=u.id ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		used, reserved := &u.Quota.Used, &u.Quota.Reserved
		err := rows.Scan(append(userFields(&u),
			&used.VMs, &used.VCPU, &used.MemoryMiB, &used.DiskBytes,
			&reserved.VMs, &reserved.VCPU, &reserved.MemoryMiB, &reserved.DiskBytes)...)
		if err != nil {
			return nil, err
		}
		u.Quota.Remaining = u.Quota.Limit.remaining(used.add(*reserved))
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s store) setQuota(ctx context.Context, by, id int64, limit Allocation) error {
	if limit.VMs < 0 || limit.VCPU < 0 || limit.MemoryMiB < 0 || limit.DiskBytes < 0 ||
		limit.VMs > 100_000 || limit.VCPU > 10_000_000 || limit.MemoryMiB > 1<<36 || limit.DiskBytes > 1<<52 {
		return bad("リソース上限が範囲外です")
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE portal_users SET max_vms=$2,max_vcpu=$3,max_memory=$4,max_disk=$5 WHERE id=$1`,
		id, limit.VMs, limit.VCPU, limit.MemoryMiB, limit.DiskBytes)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errNotFound
	}
	message := fmt.Sprintf("VM %d / vCPU %d / メモリ %d MiB / ディスク %d B", limit.VMs, limit.VCPU, limit.MemoryMiB, limit.DiskBytes)
	if err := audit(ctx, tx, by, id, "quota-update", message); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func audit(ctx context.Context, tx pgx.Tx, by, owner int64, action, message string) error {
	_, err := tx.Exec(ctx, `INSERT INTO portal_operations(actor_id,owner_id,action,state,message)
		VALUES($1,$2,$3,'succeeded',$4)`, by, owner, action, message)
	return err
}

func (s store) policy(ctx context.Context) (Policy, error) {
	var p Policy
	err := s.db.QueryRow(ctx, "SELECT revision,entries FROM portal_policy").Scan(&p.Revision, &p.Entries)
	return p, err
}

func (s store) setPolicy(ctx context.Context, by int64, p Policy) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE portal_policy SET revision=revision+1,entries=$2 WHERE revision=$1`, p.Revision, p.Entries)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errChanged
	}
	if err := audit(ctx, tx, by, by, "policy-update", fmt.Sprintf("公開リソース %d 件", len(p.Entries))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const vmColumns = `v.id,v.owner_id,u.name,v.node,v.name,v.marker,v.revision,v.allocation_revision,v.state,v.vcpu,v.memory,v.disk,
	EXISTS(SELECT 1 FROM portal_vm_locks l WHERE l.vm_id=v.id)`
const vmJoin = " FROM portal_vms v JOIN portal_users u ON u.id=v.owner_id "

func scanVM(row scanner) (VM, error) {
	var v VM
	a := &v.Allocation
	err := row.Scan(&v.ID, &v.OwnerID, &v.Owner, &v.Node, &v.Name, &v.Marker, &v.Revision, &v.AllocationRevision, &v.State,
		&a.VCPU, &a.MemoryMiB, &a.DiskBytes, &v.Busy)
	if v.State == "active" {
		a.VMs = 1
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = errNotFound
	}
	return v, err
}

func (s store) vm(ctx context.Context, id, owner int64) (VM, error) {
	return scanVM(s.db.QueryRow(ctx, "SELECT "+vmColumns+vmJoin+"WHERE v.id=$1 AND ($2::bigint=0 OR v.owner_id=$2)", id, owner))
}

func allVMs(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, owner int64) ([]VM, error) {
	rows, err := db.Query(ctx, "SELECT "+vmColumns+vmJoin+"WHERE v.state <> 'deleted' AND ($1::bigint=0 OR v.owner_id=$1) ORDER BY v.id", owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VM{}
	for rows.Next() {
		v, err := scanVM(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s store) nextVMID(ctx context.Context) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, "SELECT nextval('portal_vmids')").Scan(&id)
	return id, err
}

const operationColumns = `o.id,coalesce(o.vm_id,0),o.owner_id,u.name,o.action,o.state,o.message,
	coalesce(o.upid,''),o.created_at,o.updated_at`
const operationJoin = " FROM portal_operations o JOIN portal_users u ON u.id=o.actor_id "

func operationFields(o *Operation) []any {
	return []any{&o.ID, &o.VMID, &o.OwnerID, &o.Actor, &o.Action, &o.State, &o.Message, &o.UPID, &o.CreatedAt, &o.UpdatedAt}
}

func (s store) operations(ctx context.Context, owner, vm, before int64) ([]Operation, error) {
	rows, err := s.db.Query(ctx, "SELECT "+operationColumns+operationJoin+`WHERE
		($1::bigint=0 OR o.owner_id=$1) AND ($2::bigint=0 OR o.vm_id=$2)
		AND ($3::bigint=0 OR o.id<$3) ORDER BY o.id DESC LIMIT 75`, owner, vm, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operation{}
	for rows.Next() {
		var o Operation
		if err := rows.Scan(operationFields(&o)...); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func existingOperation(ctx context.Context, db queryer, by int64, key, hash string) (*Operation, error) {
	var op Operation
	var stored string
	err := db.QueryRow(ctx, "SELECT "+operationColumns+",o.request_hash"+operationJoin+
		"WHERE o.actor_id=$1 AND o.request_key=$2", by, key).Scan(append(operationFields(&op), &stored)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if stored != hash {
		return nil, &problem{409, "request_conflict", "同じリクエスト ID に異なる操作が指定されました"}
	}
	return &op, nil
}

type measureOwned func(context.Context, []VM) (map[int64]observation, error)

func (s store) admit(ctx context.Context, by int64, target VM, action, key, hash string, p plan, measure measureOwned) (Operation, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Operation{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,73100602))", strconv.FormatInt(by, 10)+":"+key); err != nil {
		return Operation{}, err
	}
	old, err := existingOperation(ctx, tx, by, key, hash)
	if err != nil {
		return Operation{}, err
	}
	if old != nil {
		return *old, tx.Commit(ctx)
	}
	owner, err := scanUser(tx.QueryRow(ctx, "SELECT "+userColumns+" FROM portal_users WHERE id=$1 FOR UPDATE", target.OwnerID))
	if err != nil {
		return Operation{}, err
	}
	if p.PolicyRev != 0 {
		var revision int64
		if err := tx.QueryRow(ctx, "SELECT revision FROM portal_policy FOR SHARE").Scan(&revision); err != nil {
			return Operation{}, err
		}
		if revision != p.PolicyRev {
			return Operation{}, errChanged
		}
	}
	if !p.NewVM {
		vm, err := scanVM(tx.QueryRow(ctx, "SELECT "+vmColumns+vmJoin+"WHERE v.id=$1", target.ID))
		if err != nil {
			return Operation{}, err
		}
		if vm.Revision != target.Revision || vm.State != "active" {
			return Operation{}, errChanged
		}
		if vm.Busy {
			return Operation{}, errBusy
		}
	}
	if p.Source != nil && !p.Source.Template && (p.NewVM || p.Source.ID != target.ID) {
		source, err := scanVM(tx.QueryRow(ctx, "SELECT "+vmColumns+vmJoin+"WHERE v.id=$1", p.Source.ID))
		if err != nil {
			return Operation{}, err
		}
		if source.Revision != p.Source.Revision || source.State != "active" || source.OwnerID != owner.ID {
			return Operation{}, errChanged
		}
		if source.Busy {
			return Operation{}, errBusy
		}
	}
	if p.Reserve != (Allocation{}) {
		vms, err := allVMs(ctx, tx, owner.ID)
		if err != nil {
			return Operation{}, err
		}
		stable := make([]VM, 0, len(vms))
		for _, vm := range vms {
			if vm.State == "active" && !vm.Busy {
				stable = append(stable, vm)
			}
		}
		observed, err := measure(ctx, stable)
		if err != nil {
			return Operation{}, err
		}
		if p.Source != nil && !p.Source.Template {
			state, ok := observed[p.Source.ID]
			if !ok {
				return Operation{}, unmeasurableVM(p.Source.ID)
			}
			if p.Source.Digest != state.Effective.Text("digest") {
				return Operation{}, errChanged
			}
		}
		for id, state := range observed {
			if _, err := tx.Exec(ctx, `UPDATE portal_vms SET vcpu=$2,memory=$3,disk=$4,node=$5,
				allocation_revision=allocation_revision+1 WHERE id=$1`,
				id, state.Allocation.VCPU, state.Allocation.MemoryMiB, state.Allocation.DiskBytes, state.Node); err != nil {
				return Operation{}, err
			}
		}
		if err := usage(ctx, tx, owner.ID, &owner.Quota); err != nil {
			return Operation{}, err
		}
		if err := owner.Quota.Limit.permits(owner.Quota.Used.add(owner.Quota.Reserved), p.Reserve); err != nil {
			return Operation{}, err
		}
	}
	if p.NewVM {
		if _, err := tx.Exec(ctx, `INSERT INTO portal_vms(id,owner_id,node,name,marker,state)
			VALUES($1,$2,$3,$4,$5,'pending')`, target.ID, owner.ID, target.Node, target.Name, target.Marker); err != nil {
			return Operation{}, err
		}
	}
	op := Operation{VMID: target.ID, OwnerID: owner.ID, Action: action, State: "queued"}
	err = tx.QueryRow(ctx, `INSERT INTO portal_operations(actor_id,owner_id,vm_id,action,request_key,request_hash,state,plan,
		reserve_vms,reserve_vcpu,reserve_memory,reserve_disk)
		VALUES($1,$2,$3,$4,$5,$6,'queued',$7,$8,$9,$10,$11) RETURNING id,created_at,updated_at`,
		by, owner.ID, target.ID, action, key, hash, p,
		p.Reserve.VMs, p.Reserve.VCPU, p.Reserve.MemoryMiB, p.Reserve.DiskBytes).Scan(&op.ID, &op.CreatedAt, &op.UpdatedAt)
	if err != nil {
		return Operation{}, err
	}
	if err := tx.QueryRow(ctx, "SELECT name FROM portal_users WHERE id=$1", by).Scan(&op.Actor); err != nil {
		return Operation{}, err
	}
	ids := []int64{target.ID}
	if p.Source != nil && !p.Source.Template && p.Source.ID != target.ID {
		ids = append(ids, p.Source.ID)
	}
	for _, id := range ids {
		tag, err := tx.Exec(ctx, `INSERT INTO portal_vm_locks(vm_id,operation_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, op.ID)
		if err != nil {
			return Operation{}, err
		}
		if tag.RowsAffected() != 1 {
			return Operation{}, errBusy
		}
	}
	return op, tx.Commit(ctx)
}

func (s store) pending(ctx context.Context) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM portal_operations WHERE state NOT IN ('succeeded','failed')
		ORDER BY updated_at,id LIMIT 40`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (s store) getJob(ctx context.Context, id int64) (job, error) {
	var j job
	err := s.db.QueryRow(ctx, "SELECT "+operationColumns+",o.plan,coalesce(o.outcome,'')"+
		operationJoin+"WHERE o.id=$1 AND o.state NOT IN ('succeeded','failed')", id).Scan(append(operationFields(&j.Operation), &j.Plan, &j.Outcome)...)
	if err == nil {
		j.VM, err = s.vm(ctx, j.VMID, 0)
	}
	return j, err
}

func (s store) jobState(ctx context.Context, id int64, state, message, upid, outcome string) error {
	_, err := s.db.Exec(ctx, `UPDATE portal_operations SET state=$2,message=$3,upid=COALESCE(NULLIF($4,''),upid),
		outcome=COALESCE(NULLIF($5,''),outcome),updated_at=now() WHERE id=$1 AND state NOT IN ('succeeded','failed')`,
		id, state, message, upid, outcome)
	return err
}

func markDispatching(ctx context.Context, conn *pgxpool.Conn, id int64, p plan) error {
	tag, err := conn.Exec(ctx, `UPDATE portal_operations SET state='dispatching',message=$2,plan=$3,
		dispatched_at=now(),updated_at=now() WHERE id=$1 AND state='queued'
		AND ($4::bigint=0 OR EXISTS(SELECT 1 FROM portal_policy WHERE revision=$4 FOR SHARE))`,
		id, "Proxmox VE に送信しています", p, p.PolicyRev)
	if err == nil && tag.RowsAffected() != 1 {
		return errChanged
	}
	return err
}

func cloneInFlight(ctx context.Context, db queryer, j job) (bool, error) {
	var active bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM portal_operations
		WHERE id<>$1 AND state NOT IN ('queued','succeeded','failed')
		AND plan->>'Worker'='qmclone' AND plan->>'TaskVM'=$2)`,
		j.ID, strconv.FormatInt(j.Plan.TaskVM, 10)).Scan(&active)
	return active, err
}

func (s store) taskAssigned(ctx context.Context, upid string) (bool, error) {
	var assigned bool
	err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM portal_operations WHERE upid=$1)", upid).Scan(&assigned)
	return assigned, err
}

func (s store) finish(ctx context.Context, j job, state, message string, observed *observation, remove bool) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, "SELECT id FROM portal_users WHERE id=$1 FOR UPDATE", j.OwnerID).Scan(new(int64)); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE portal_operations SET state=$2,message=$3,plan=NULL,updated_at=now(),
		reserve_vms=0,reserve_vcpu=0,reserve_memory=0,reserve_disk=0 WHERE id=$1 AND state NOT IN ('succeeded','failed')`,
		j.ID, state, message)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errChanged
	}
	switch {
	case remove:
		_, err = tx.Exec(ctx, `UPDATE portal_vms SET state='deleted',revision=revision+1,
			allocation_revision=allocation_revision+1,vcpu=0,memory=0,disk=0 WHERE id=$1`, j.VMID)
	case observed != nil:
		a := observed.Allocation
		_, err = tx.Exec(ctx, `UPDATE portal_vms SET state='active',node=$2,revision=revision+1,
			allocation_revision=allocation_revision+1,vcpu=$3,memory=$4,disk=$5 WHERE id=$1`,
			j.VMID, observed.Node, a.VCPU, a.MemoryMiB, a.DiskBytes)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM portal_vm_locks WHERE operation_id=$1", j.ID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s store) idleSync(ctx context.Context, vm VM, state observation) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, "SELECT id FROM portal_users WHERE id=$1 FOR UPDATE", vm.OwnerID).Scan(new(int64)); err != nil {
		return err
	}
	a := state.Allocation
	tag, err := tx.Exec(ctx, `UPDATE portal_vms v SET node=$4,vcpu=$5,memory=$6,disk=$7,
		allocation_revision=allocation_revision+1
		WHERE id=$1 AND revision=$2 AND allocation_revision=$3 AND v.state='active'
		AND NOT EXISTS(SELECT 1 FROM portal_vm_locks l WHERE l.vm_id=v.id)`,
		vm.ID, vm.Revision, vm.AllocationRevision, state.Node, a.VCPU, a.MemoryMiB, a.DiskBytes)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errChanged
	}
	return tx.Commit(ctx)
}
