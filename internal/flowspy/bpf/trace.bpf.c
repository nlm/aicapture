// SPDX-License-Identifier: MIT OR GPL-2.0-only
//
// Process-scoped socket flow tracing for aicapture's flow collector.
//
// The program is CO-RE and intentionally keeps its exit event payloads
// bounded: the first client send payload (up to 1024 bytes) and DNS-sized
// receive payloads are copied only long enough for userspace to extract
// DNS names, TLS/QUIC SNI, and plaintext HTTP Host headers. No bodies,
// headers, or paths are stored or exported.
//
// Kernel types below are minimal CO-RE definitions; field offsets are
// relocated against the running kernel's BTF at load time.

typedef unsigned char __u8;
typedef unsigned short __u16;
typedef unsigned int __u32;
typedef unsigned long long __u64;
typedef signed char __s8;
typedef short __s16;
typedef int __s32;
typedef long long __s64;
typedef __u16 __be16;
typedef __u32 __be32;

#define SEC(name) __attribute__((section(name), used))
#define __always_inline inline __attribute__((always_inline))
#define NULL ((void *)0)
#define __uint(name, val) int (*name)[val]
#define __type(name, val) typeof(val) *name

#define AF_INET 2
#define AF_INET6 10

#define EVENT_OPEN 1
#define EVENT_SEND 2
#define EVENT_RECV 3
#define EVENT_CLOSE 4
#define EVENT_WAKE 5

#define LOST_EVENTS 0 /* no room for a payload, or for a connection */
#define LOST_SCOPE 1  /* the process list was full */

#define FLAG_PAYLOAD 1
#define FLAG_CLOSED 2 /* but there was no room to report it */

#define REPORT_INTERVAL_NS 100000000ULL

#define PAYLOAD_CAP 1024

/* iov_iter layouts: 6.3+ (iter_type/__iov/__ubuf_iovec) vs pre-6.3
 * (type/iov), which also shifted the ITER_IOVEC enum value. In the legacy
 * layout bit 0 of type carries the data direction (write/source sets it), so
 * it must be masked off when checking the iterator kind. */
#define ITER_UBUF 0
#define ITER_IOVEC 1
#define ITER_IOVEC_LEGACY 0
#define ITER_LEGACY_DIR 1

/* __builtin_preserve_field_info() kind (enum bpf_field_info_kind). */
#define BPF_FIELD_EXISTS 2
#define bpf_core_field_exists(field) \
	__builtin_preserve_field_info(field, BPF_FIELD_EXISTS)

#define BPF_MAP_TYPE_HASH 1
#define BPF_MAP_TYPE_ARRAY 2
#define BPF_MAP_TYPE_LRU_HASH 9
#define BPF_MAP_TYPE_RINGBUF 27
#define BPF_ANY 0
#define BPF_NOEXIST 1

#if __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
#define bpf_ntohs(x) __builtin_bswap16(x)
#else
#define bpf_ntohs(x) (x)
#endif

struct task_struct;

/* Kernel-mirrored records; accesses are CO-RE relocated by name. */
#pragma clang attribute push(__attribute__((preserve_access_index)), apply_to = record)

struct in6_addr {
	__u8 in6_u[16];
};

struct sock_common {
	__be32 skc_daddr;
	__be32 skc_rcv_saddr;
	__u32 skc_hash;
	__be16 skc_dport;
	__u16 skc_num;
	__u16 skc_family;
	volatile __u8 skc_state;
	struct in6_addr skc_v6_daddr;
	struct in6_addr skc_v6_rcv_saddr;
};

struct sock {
	struct sock_common __sk_common;
	__u16 sk_protocol;
	__u16 sk_type;
};

struct socket {
	short type;
	struct sock *sk;
};

struct iovec {
	void *iov_base;
	__u64 iov_len;
};

struct iov_iter {
	/* Kernel 6.3+ layout. */
	__u8 iter_type;
	__u64 iov_offset;
	union {
		struct iovec __ubuf_iovec;
		struct {
			const struct iovec *__iov;
			__u64 count;
		};
	};
	unsigned long nr_segs;
	/* Kernel 5.8-6.2 layout; only accessed behind field-exists guards. */
	__u8 type;
	const struct iovec *iov;
};

struct msghdr {
	void *msg_name;
	int msg_namelen;
	struct iov_iter msg_iter;
};

struct task_struct {
	int pid;
	int tgid;
	struct task_struct *real_parent;
};

#pragma clang attribute pop

/* What is known of a connection. Events carry all of it, so whatever one that
 * was missed would have told is in the next, or in the map. */
struct flow {
	__u64 born; /* tells connections with the same addresses apart */
	__u64 last;
	__u64 reported;
	__u64 bytes_out;
	__u64 bytes_in;
	__u64 packets_out;
	__u64 packets_in;
	__u32 flags;
	__u32 pad;
	__u8 comm[16];
};

/* Local ABI records shared with Go via BTF / bpf2go. Followed by payload_len
 * bytes of payload. */
struct event {
	__u64 ktime_ns;
	struct flow flow;
	__u32 kind;
	__u32 pid;
	__u32 protocol;
	__u32 family;
	__u32 payload_len;
	__u32 pad;
	__u16 sport;
	__u16 dport;
	__u8 pad2[4];
	__u8 comm[16];
	__u8 saddr[16];
	__u8 daddr[16];
};

struct tuple {
	__u32 protocol;
	__u32 family;
	__u16 sport;
	__u16 dport;
	__u8 saddr[16];
	__u8 daddr[16];
};

struct flow_key {
	__u32 pid;
	__u32 protocol;
	__u32 family;
	__u16 sport;
	__u16 dport;
	__u8 saddr[16];
	__u8 daddr[16];
};

struct recv_saved {
	__u64 base;
	__u64 len;
	__u64 skip;
};

/* Keeps the shared ring buffer event layout in the ELF BTF so bpf2go can
 * generate the matching Go type. Never written or read at runtime. */
struct event *event_type_hint;
struct flow *flow_type_hint;

/* Classic tracepoint context layouts (stable tracepoint ABI). */
struct sched_exec_ctx {
	__u64 common;
	__u32 filename_loc;
	__s32 pid;
	__s32 old_pid;
};

struct sched_exit_ctx {
	__u64 common;
	char comm[16];
	__s32 pid;
	__s32 prio;
};

/* BPF helpers (ids from linux/bpf.h helper enum). */
static void *(*bpf_map_lookup_elem)(void *map, const void *key) = (void *)1;
static long (*bpf_map_update_elem)(void *map, const void *key, const void *value,
				   __u64 flags) = (void *)2;
static long (*bpf_map_delete_elem)(void *map, const void *key) = (void *)3;
static __u64 (*bpf_ktime_get_ns)(void) = (void *)5;
static __u64 (*bpf_get_current_pid_tgid)(void) = (void *)14;
static long (*bpf_get_current_comm)(void *buf, __u32 size_of_buf) = (void *)16;
static long (*bpf_probe_read_user)(void *dst, __u32 size,
				   const void *unsafe_ptr) = (void *)112;
static long (*bpf_probe_read_kernel)(void *dst, __u32 size,
				     const void *unsafe_ptr) = (void *)113;
static void *(*bpf_ringbuf_reserve)(void *ringbuf, __u64 size,
				    __u64 flags) = (void *)131;
static void (*bpf_ringbuf_submit)(void *data, __u64 flags) = (void *)132;
static struct task_struct *(*bpf_get_current_task)(void) = (void *)35;

char __license[] SEC("license") = "Dual MIT/GPL";

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__type(key, __u32);
	__type(value, __u8);
	__uint(max_entries, 32768);
} scope_pids SEC(".maps");

/* Program starts outside the scope. They come from anyone, so they must not
 * take room from the events of agents. Each is a __u64 pid. */
struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 1 << 16);
} execs SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__type(key, __u32);
	__type(value, __u64);
	__uint(max_entries, 2);
} lost SEC(".maps");

/* Not an LRU map, which would drop totals without anyone noticing. Userspace
 * removes idle connections. */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__type(key, struct flow_key);
	__type(value, struct flow);
	__uint(max_entries, 65536);
} flow_state SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, __u64);
	__type(value, struct recv_saved);
	__uint(max_entries, 4096);
} send_state SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_LRU_HASH);
	__type(key, __u64);
	__type(value, struct recv_saved);
	__uint(max_entries, 4096);
} recv_state SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 1 << 20);
} events SEC(".maps");

static __always_inline void count_lost(__u32 what)
{
	__u64 *n = bpf_map_lookup_elem(&lost, &what);

	if (n)
		__sync_fetch_and_add(n, 1);
}

static __always_inline __u32 current_tgid(void)
{
	return (__u32)(bpf_get_current_pid_tgid() >> 32);
}

static __always_inline int in_scope(__u32 tgid)
{
	return bpf_map_lookup_elem(&scope_pids, &tgid) != NULL;
}

static __always_inline int parent_in_scope(void)
{
	struct task_struct *task = bpf_get_current_task();
	struct task_struct *parent = NULL;
	int tgid = 0;

	if (!task)
		return 0;
	bpf_probe_read_kernel(&parent, sizeof(parent),
			      __builtin_preserve_access_index(&task->real_parent));
	if (!parent)
		return 0;
	bpf_probe_read_kernel(&tgid, sizeof(tgid),
			      __builtin_preserve_access_index(&parent->tgid));
	return tgid > 0 && in_scope((__u32)tgid);
}

static __always_inline struct sock *socket_get_sk(struct socket *sock)
{
	struct sock *sk = NULL;

	if (!sock)
		return NULL;
	bpf_probe_read_kernel(&sk, sizeof(sk),
			      __builtin_preserve_access_index(&sock->sk));
	return sk;
}

/* read_sk_tuple reads the socket 5-tuple into t. Returns 1 for IPv4/IPv6. */
static __always_inline int read_sk_tuple(struct sock *sk, struct tuple *t)
{
	__u16 family = 0, num = 0, proto = 0;
	__be16 dport = 0;

	bpf_probe_read_kernel(&family, sizeof(family),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_family));
	if (family != AF_INET && family != AF_INET6)
		return 0;

	bpf_probe_read_kernel(&num, sizeof(num),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_num));
	bpf_probe_read_kernel(&dport, sizeof(dport),
			      __builtin_preserve_access_index(&sk->__sk_common.skc_dport));
	bpf_probe_read_kernel(&proto, sizeof(proto),
			      __builtin_preserve_access_index(&sk->sk_protocol));

	__builtin_memset(t, 0, sizeof(*t));
	t->family = family;
	t->protocol = proto;
	t->sport = num;
	t->dport = bpf_ntohs(dport);

	if (family == AF_INET6) {
		bpf_probe_read_kernel(t->saddr, 16,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_v6_rcv_saddr));
		bpf_probe_read_kernel(t->daddr, 16,
				      __builtin_preserve_access_index(&sk->__sk_common.skc_v6_daddr));
	} else {
		__be32 s = 0, d = 0;

		bpf_probe_read_kernel(&s, sizeof(s),
				      __builtin_preserve_access_index(&sk->__sk_common.skc_rcv_saddr));
		bpf_probe_read_kernel(&d, sizeof(d),
				      __builtin_preserve_access_index(&sk->__sk_common.skc_daddr));
		__builtin_memcpy(t->saddr, &s, 4);
		__builtin_memcpy(t->daddr, &d, 4);
	}
	return 1;
}

/* apply_msg_name overrides the destination for unconnected sendto/recvfrom. */
static __always_inline void apply_msg_name(struct msghdr *msg, struct tuple *t)
{
	void *name = NULL;
	int namelen = 0;
	__u16 family = 0;
	const __u8 *p;
	__be16 port = 0;

	if (!msg)
		return;
	bpf_probe_read_kernel(&name, sizeof(name),
			      __builtin_preserve_access_index(&msg->msg_name));
	bpf_probe_read_kernel(&namelen, sizeof(namelen),
			      __builtin_preserve_access_index(&msg->msg_namelen));
	if (!name || namelen < 8)
		return;

	p = (const __u8 *)name;
	bpf_probe_read_kernel(&family, sizeof(family), p);
	bpf_probe_read_kernel(&port, sizeof(port), p + 2);
	if (port == 0)
		return;

	if (family == AF_INET && namelen >= 8) {
		__u8 addr[4];

		bpf_probe_read_kernel(addr, sizeof(addr), p + 4);
		__builtin_memset(t->daddr, 0, 16);
		__builtin_memcpy(t->daddr, addr, 4);
		t->dport = bpf_ntohs(port);
		t->family = AF_INET;
	} else if (family == AF_INET6 && namelen >= 24) {
		__u8 addr[16];

		bpf_probe_read_kernel(addr, sizeof(addr), p + 8);
		__builtin_memset(t->daddr, 0, 16);
		__builtin_memcpy(t->daddr, addr, 16);
		t->dport = bpf_ntohs(port);
		t->family = AF_INET6;
	}
}

static __always_inline void make_flow_key(__u32 tgid, const struct tuple *t,
					  struct flow_key *key)
{
	__builtin_memset(key, 0, sizeof(*key));
	key->pid = tgid;
	key->protocol = t->protocol;
	key->family = t->family;
	key->sport = t->sport;
	key->dport = t->dport;
	__builtin_memcpy(key->saddr, t->saddr, 16);
	__builtin_memcpy(key->daddr, t->daddr, 16);
}

static __always_inline int tuple_valid(const struct tuple *t)
{
	if (t->dport == 0)
		return 0;
	if (t->family == AF_INET)
		return t->daddr[0] | t->daddr[1] | t->daddr[2] | t->daddr[3];
	return t->daddr[0] | t->daddr[1] | t->daddr[2] | t->daddr[3] |
	       t->daddr[4] | t->daddr[5] | t->daddr[6] | t->daddr[7] |
	       t->daddr[8] | t->daddr[9] | t->daddr[10] | t->daddr[11] |
	       t->daddr[12] | t->daddr[13] | t->daddr[14] | t->daddr[15];
}

static __always_inline int is_loopback(const struct tuple *t)
{
	const __u32 *a = (const __u32 *)t->daddr;

	if (t->family == AF_INET)
		return t->daddr[0] == 127;
	return a[0] == 0 && a[1] == 0 &&
	       ((a[2] == 0 && t->daddr[12] == 0 && t->daddr[13] == 0 &&
		 t->daddr[14] == 0 && t->daddr[15] == 1) ||
		(t->daddr[8] == 0 && t->daddr[9] == 0 && t->daddr[10] == 0xff &&
		 t->daddr[11] == 0xff && t->daddr[12] == 127));
}

/* Traffic within the machine is of no interest, except for the names that a
 * local DNS resolver returns. */
static __always_inline int is_watched(const struct tuple *t)
{
	return tuple_valid(t) && (t->dport == 53 || !is_loopback(t));
}

static __always_inline void event_fill(struct event *e, __u32 kind, __u32 tgid,
				       const struct tuple *t, const struct flow *f)
{
	__builtin_memset(e, 0, sizeof(*e));
	e->ktime_ns = bpf_ktime_get_ns();
	e->kind = kind;
	e->pid = tgid;
	bpf_get_current_comm(e->comm, sizeof(e->comm));
	if (f)
		e->flow = *f;
	if (t) {
		e->protocol = t->protocol;
		e->family = t->family;
		e->sport = t->sport;
		e->dport = t->dport;
		__builtin_memcpy(e->saddr, t->saddr, 16);
		__builtin_memcpy(e->daddr, t->daddr, 16);
	}
}

static __always_inline int emit(__u32 kind, __u32 tgid, const struct tuple *t,
				const struct flow *f)
{
	struct event *e = bpf_ringbuf_reserve(&events, sizeof(*e), 0);

	if (!e)
		return 0;
	event_fill(e, kind, tgid, t, f);
	bpf_ringbuf_submit(e, 0);
	return 1;
}

/* The flow of a connection, made if needed. */
static __always_inline struct flow *get_flow(const struct flow_key *key)
{
	struct flow *f = bpf_map_lookup_elem(&flow_state, key);
	struct flow fresh;

	/* A closed one is only still there for userspace to see its totals. */
	if (f && !(f->flags & FLAG_CLOSED))
		return f;
	__builtin_memset(&fresh, 0, sizeof(fresh));
	fresh.born = bpf_ktime_get_ns();
	fresh.last = fresh.born;
	bpf_get_current_comm(fresh.comm, sizeof(fresh.comm));
	bpf_map_update_elem(&flow_state, key, &fresh, f ? BPF_ANY : BPF_NOEXIST);
	return bpf_map_lookup_elem(&flow_state, key);
}

/*
 * copy_user_payload copies up to cap bytes from a user buffer into dst
 * (ring buffer memory) using fixed 8-byte/1-byte helper sizes so the
 * verifier can prove every access stays inside dst.
 */
static __always_inline __u32 copy_user_payload(__u8 *dst, __u32 cap,
					       const __u8 *src, __u64 avail,
					       __u64 skip)
{
	__u32 n, full;
	const __u8 *base;

	if (skip >= avail)
		return 0;
	avail -= skip;
	n = cap;
	if (avail < (__u64)n)
		n = (__u32)avail;
	if (n == 0)
		return 0;
	base = src + skip;
	full = n & ~7U;

	for (int i = 0; i < 128; i++) {
		__u32 off = (__u32)i * 8U;

		if (off >= full)
			break;
		if (bpf_probe_read_user(dst + off, 8, base + off) != 0)
			return off;
	}
	for (int i = 0; i < 7; i++) {
		__u32 off = full + (__u32)i;

		if (off >= n)
			break;
		if (bpf_probe_read_user(dst + off, 1, base + off) != 0)
			return off;
	}
	return n;
}

/*
 * iter_from_iov resolves the iovec containing the current iterator offset.
 * The kernel copies userspace iovec arrays into kernel memory (import_iovec),
 * so iov and its entries are kernel addresses and must be read with
 * bpf_probe_read_kernel; only the user data buffers use probe_read_user.
 */
static __always_inline int iter_from_iov(const struct iovec *iov,
					 unsigned long nr_segs, __u64 skip,
					 struct recv_saved *out)
{
	if (!iov || nr_segs == 0)
		return 0;
	for (int i = 0; i < 4; i++) {
		const __u8 *ent;
		void *ubase = NULL;
		__u64 ulen = 0;

		if ((unsigned long)i >= nr_segs)
			break;
		ent = (const __u8 *)iov + i * 16;
		if (bpf_probe_read_kernel(&ubase, 8, ent) != 0)
			break;
		if (bpf_probe_read_kernel(&ulen, 8, ent + 8) != 0)
			break;
		if (!ubase)
			break;
		if (skip >= ulen) {
			skip -= ulen;
			continue;
		}
		out->base = (__u64)ubase;
		out->len = ulen;
		out->skip = skip;
		return 1;
	}
	return 0;
}

/* Current iov_iter layout (kernel 6.3+): __iov points at struct iovec[]. */
static __always_inline int iter_user_iov_new(struct msghdr *msg, __u64 skip,
					     struct recv_saved *out)
{
	const struct iovec *iov = NULL;
	unsigned long nr_segs = 0;

	bpf_probe_read_kernel(&iov, 8,
			      __builtin_preserve_access_index(&msg->msg_iter.__iov));
	bpf_probe_read_kernel(&nr_segs, 8,
			      __builtin_preserve_access_index(&msg->msg_iter.nr_segs));
	return iter_from_iov(iov, nr_segs, skip, out);
}

/* Legacy iov_iter layout (kernel 5.8-6.2): iov points at struct iovec[]. */
static __always_inline int iter_user_iov_legacy(struct msghdr *msg, __u64 skip,
						struct recv_saved *out)
{
	const struct iovec *iov = NULL;
	unsigned long nr_segs = 0;

	bpf_probe_read_kernel(&iov, 8,
			      __builtin_preserve_access_index(&msg->msg_iter.iov));
	bpf_probe_read_kernel(&nr_segs, 8,
			      __builtin_preserve_access_index(&msg->msg_iter.nr_segs));
	return iter_from_iov(iov, nr_segs, skip, out);
}

/*
 * Locate the user buffer referenced by msg's iterator without copying.
 *
 * Supports both iov_iter layouts:
 *  - kernel 6.3+: u8 iter_type, iov_offset, union { __ubuf_iovec; __iov; },
 *    nr_segs; ITER_UBUF=0, ITER_IOVEC=1.
 *  - kernel 5.8-6.2: u8 type, iov_offset, const struct iovec *iov, nr_segs;
 *    ITER_IOVEC=0 with bit 0 carrying direction (write/source = 1).
 * Field-existence checks select the layout and guard each layout-specific
 * field so the unused branch is dead and its CO-RE relocations are pruned.
 */
static __always_inline int iter_user_region(struct msghdr *msg,
					    struct recv_saved *out)
{
	__u64 iov_offset = 0;

	if (!msg)
		return 0;
	if (bpf_core_field_exists(msg->msg_iter.iter_type)) {
		__u8 iter_type = 0;

		bpf_probe_read_kernel(&iter_type, 1,
				      __builtin_preserve_access_index(&msg->msg_iter.iter_type));
		bpf_probe_read_kernel(&iov_offset, 8,
				      __builtin_preserve_access_index(&msg->msg_iter.iov_offset));
		if (iter_type == ITER_UBUF) {
			const void *base = NULL;
			__u64 len = 0;

			if (!bpf_core_field_exists(msg->msg_iter.__ubuf_iovec.iov_base))
				return 0;
			bpf_probe_read_kernel(&base, 8,
					      __builtin_preserve_access_index(&msg->msg_iter.__ubuf_iovec.iov_base));
			bpf_probe_read_kernel(&len, 8,
					      __builtin_preserve_access_index(&msg->msg_iter.__ubuf_iovec.iov_len));
			if (!base)
				return 0;
			out->base = (__u64)base;
			out->len = len;
			out->skip = iov_offset;
			return 1;
		}
		if (iter_type == ITER_IOVEC) {
			if (!bpf_core_field_exists(msg->msg_iter.__iov))
				return 0;
			return iter_user_iov_new(msg, iov_offset, out);
		}
		return 0;
	}
	if (bpf_core_field_exists(msg->msg_iter.type)) {
		__u8 type = 0;

		bpf_probe_read_kernel(&type, 1,
				      __builtin_preserve_access_index(&msg->msg_iter.type));
		bpf_probe_read_kernel(&iov_offset, 8,
				      __builtin_preserve_access_index(&msg->msg_iter.iov_offset));
		if ((type & ~ITER_LEGACY_DIR) != ITER_IOVEC_LEGACY)
			return 0;
		if (!bpf_core_field_exists(msg->msg_iter.iov))
			return 0;
		return iter_user_iov_legacy(msg, iov_offset, out);
	}
	return 0;
}

/* A flow that starts or goes on: emit an event if it tells something new. */
static __always_inline void report(__u32 kind, __u32 tgid, const struct tuple *t,
				   const struct flow_key *key, __u32 size,
				   const struct recv_saved *data)
{
	struct flow *f = get_flow(key);
	__u64 now = bpf_ktime_get_ns();
	struct event *e;
	int payload = 0;

	if (!f) {
		count_lost(LOST_EVENTS);
		return;
	}
	f->last = now;
	if (kind == EVENT_SEND) {
		__sync_fetch_and_add(&f->bytes_out, size);
		__sync_fetch_and_add(&f->packets_out, 1);
		payload = data && !(f->flags & FLAG_PAYLOAD);
	} else if (kind == EVENT_RECV) {
		__sync_fetch_and_add(&f->bytes_in, size);
		__sync_fetch_and_add(&f->packets_in, 1);
		/* Receive payloads are only needed for DNS answers. */
		payload = data && (t->sport == 53 || t->dport == 53);
	}
	if (!payload) {
		/* Without room, a later event or a look at the map will tell. */
		if (now - f->reported >= REPORT_INTERVAL_NS && emit(kind, tgid, t, f))
			f->reported = now;
		return;
	}
	e = bpf_ringbuf_reserve(&events, sizeof(*e) + PAYLOAD_CAP, 0);
	if (!e) {
		count_lost(LOST_EVENTS);
		return;
	}
	if (kind == EVENT_SEND)
		f->flags |= FLAG_PAYLOAD;
	f->reported = now;
	event_fill(e, kind, tgid, t, f);
	e->payload_len = copy_user_payload((__u8 *)(e + 1), size > PAYLOAD_CAP ? PAYLOAD_CAP : size,
					   (const __u8 *)data->base, data->len, data->skip);
	bpf_ringbuf_submit(e, 0);
}

/* TCP client connect. */
SEC("fentry/tcp_connect")
int on_tcp_connect(unsigned long long *ctx)
{
	struct sock *sk = (struct sock *)ctx[0];
	__u32 tgid = current_tgid();
	struct tuple t;
	struct flow_key key;

	if (!in_scope(tgid))
		return 0;
	if (!read_sk_tuple(sk, &t))
		return 0;
	if (!is_watched(&t))
		return 0;
	make_flow_key(tgid, &t, &key);
	report(EVENT_OPEN, tgid, &t, &key, 0, NULL);
	return 0;
}

/* Save the user buffer region for a sendmsg entry so fexit can read it. */
static __always_inline void save_send_region(struct msghdr *msg)
{
	struct recv_saved saved;
	__u64 tid;

	if (!in_scope(current_tgid()))
		return;
	if (!iter_user_region(msg, &saved))
		return;
	tid = bpf_get_current_pid_tgid();
	bpf_map_update_elem(&send_state, &tid, &saved, BPF_ANY);
}

SEC("fentry/tcp_sendmsg")
int on_tcp_sendmsg_entry(unsigned long long *ctx)
{
	save_send_region((struct msghdr *)ctx[1]);
	return 0;
}

SEC("fentry/udp_sendmsg")
int on_udp_sendmsg_entry(unsigned long long *ctx)
{
	save_send_region((struct msghdr *)ctx[1]);
	return 0;
}

SEC("fentry/udpv6_sendmsg")
int on_udpv6_sendmsg_entry(unsigned long long *ctx)
{
	save_send_region((struct msghdr *)ctx[1]);
	return 0;
}

/* Send path completion shared by TCP and UDP protocol sendmsg handlers. */
static __always_inline int handle_send_exit(struct sock *sk, struct msghdr *msg,
					    int ret)
{
	__u32 tgid;
	struct tuple t;
	struct flow_key key;
	__u64 tid = bpf_get_current_pid_tgid();
	struct recv_saved saved;
	int have_saved = 0;

	{
		struct recv_saved *sp = bpf_map_lookup_elem(&send_state, &tid);

		if (sp) {
			bpf_probe_read_kernel(&saved, sizeof(saved), sp);
			have_saved = 1;
			bpf_map_delete_elem(&send_state, &tid);
		}
	}

	if (ret <= 0)
		return 0;
	tgid = current_tgid();
	if (!in_scope(tgid))
		return 0;
	if (!sk)
		return 0;
	if (!read_sk_tuple(sk, &t))
		return 0;
	apply_msg_name(msg, &t);
	if (!is_watched(&t))
		return 0;

	make_flow_key(tgid, &t, &key);
	report(EVENT_SEND, tgid, &t, &key, (__u32)ret, have_saved && saved.base ? &saved : NULL);
	return 0;
}

SEC("fexit/tcp_sendmsg")
int on_tcp_sendmsg_exit(unsigned long long *ctx)
{
	return handle_send_exit((struct sock *)ctx[0], (struct msghdr *)ctx[1],
				(int)(long)ctx[3]);
}

SEC("fexit/udp_sendmsg")
int on_udp_sendmsg_exit(unsigned long long *ctx)
{
	return handle_send_exit((struct sock *)ctx[0], (struct msghdr *)ctx[1],
				(int)(long)ctx[3]);
}

SEC("fexit/udpv6_sendmsg")
int on_udpv6_sendmsg_exit(unsigned long long *ctx)
{
	return handle_send_exit((struct sock *)ctx[0], (struct msghdr *)ctx[1],
				(int)(long)ctx[3]);
}

SEC("fentry/sock_recvmsg")
int on_sock_recvmsg_entry(unsigned long long *ctx)
{
	struct socket *sock = (struct socket *)ctx[0];
	struct msghdr *msg = (struct msghdr *)ctx[1];
	__u32 tgid = current_tgid();
	__u64 tid;
	struct recv_saved saved;

	if (!in_scope(tgid))
		return 0;
	if (!msg)
		return 0;
	if (!iter_user_region(msg, &saved))
		return 0;
	tid = bpf_get_current_pid_tgid();
	bpf_map_update_elem(&recv_state, &tid, &saved, BPF_ANY);
	(void)sock;
	return 0;
}

/* Receive path completion: count received bytes and copy DNS-sized payloads. */
SEC("fexit/sock_recvmsg")
int on_sock_recvmsg_exit(unsigned long long *ctx)
{
	struct socket *sock = (struct socket *)ctx[0];
	struct msghdr *msg = (struct msghdr *)ctx[1];
	int ret = (int)(long)ctx[3];
	__u32 tgid;
	struct sock *sk;
	struct tuple t;
	struct flow_key key;
	__u64 tid;
	struct recv_saved saved;
	int have_saved = 0;

	tid = bpf_get_current_pid_tgid();
	{
		struct recv_saved *sp = bpf_map_lookup_elem(&recv_state, &tid);

		if (sp) {
			bpf_probe_read_kernel(&saved, sizeof(saved), sp);
			have_saved = 1;
			bpf_map_delete_elem(&recv_state, &tid);
		}
	}

	if (ret <= 0)
		return 0;
	tgid = current_tgid();
	if (!in_scope(tgid))
		return 0;
	sk = socket_get_sk(sock);
	if (!sk)
		return 0;
	if (!read_sk_tuple(sk, &t))
		return 0;
	apply_msg_name(msg, &t);
	if (!is_watched(&t))
		return 0;

	make_flow_key(tgid, &t, &key);
	report(EVENT_RECV, tgid, &t, &key, (__u32)ret, have_saved && saved.base ? &saved : NULL);
	return 0;
}

/* Socket release: emit Close when a scoped process closes a socket. */
SEC("fentry/__sock_release")
int on_sock_release(unsigned long long *ctx)
{
	struct socket *sock = (struct socket *)ctx[0];
	__u32 tgid = current_tgid();
	struct sock *sk;
	struct tuple t;
	struct flow_key key;
	struct flow *f;

	if (!in_scope(tgid))
		return 0;
	sk = socket_get_sk(sock);
	if (!sk)
		return 0;
	if (!read_sk_tuple(sk, &t))
		return 0;
	if (!is_watched(&t))
		return 0;
	make_flow_key(tgid, &t, &key);
	f = bpf_map_lookup_elem(&flow_state, &key);
	if (emit(EVENT_CLOSE, tgid, &t, f))
		bpf_map_delete_elem(&flow_state, &key);
	else if (f)
		f->flags |= FLAG_CLOSED; /* userspace looks at the map and removes it */
	return 0;
}

/* A program was started: extend the scope to it if an agent did that. */
SEC("tracepoint/sched/sched_process_exec")
int on_sched_process_exec(struct sched_exec_ctx *ctx)
{
	__u32 tgid = current_tgid();

	if (!tgid)
		tgid = (__u32)ctx->pid;
	if (!tgid)
		return 0;
	if (!in_scope(tgid)) {
		__u8 one = 1;

		if (!parent_in_scope()) {
			/* Userspace has to tell whether this is an agent. */
			__u64 *pid = bpf_ringbuf_reserve(&execs, sizeof(*pid), 0);

			if (pid) { /* else the next look at /proc finds it */
				*pid = tgid;
				bpf_ringbuf_submit(pid, 0);
			}
			return 0;
		}
		/* Children can connect before userspace gets to add them. */
		if (bpf_map_update_elem(&scope_pids, &tgid, &one, BPF_ANY))
			count_lost(LOST_SCOPE);
	}
	emit(EVENT_WAKE, tgid, NULL, NULL); /* without room, the next tick will do */
	return 0;
}

/* Exit wakeup: notify userspace when a scoped process group exits. */
SEC("tracepoint/sched/sched_process_exit")
int on_sched_process_exit(struct sched_exit_ctx *ctx)
{
	__u32 tgid = current_tgid();

	if (!tgid)
		tgid = (__u32)ctx->pid;
	/* Approximate the newer group_dead flag without a field dependency:
	 * only the thread group leader's exit wakes userspace. */
	if (!tgid || ctx->pid != (__s32)tgid)
		return 0;
	if (!in_scope(tgid))
		return 0;
	emit(EVENT_WAKE, tgid, NULL, NULL); /* without room, the next tick will do */
	return 0;
}

/* The process is gone for good. When it exits, its sockets are still to be
 * closed, so that would be too early. */
SEC("tp_btf/sched_process_free")
int on_sched_process_free(unsigned long long *ctx)
{
	struct task_struct *task = (struct task_struct *)ctx[0];
	__u32 pid = 0;

	bpf_probe_read_kernel(&pid, sizeof(pid), __builtin_preserve_access_index(&task->pid));
	bpf_map_delete_elem(&scope_pids, &pid);
	return 0;
}
