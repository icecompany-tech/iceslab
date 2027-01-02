#!/usr/bin/env bash
# Sourced by the installer and updater. dc selects their isolated Compose project.
declare -A old_worker_ids=()
declare -a recovery_restarted_worker_roles=()
declare -a recovery_existing_worker_roles=()

# River's producer report interval in v0.51.2 is ten minutes.  A recovery
# readiness timeout must not be used as a substitute for that interval.
river_report_interval_seconds=600

worker_query() {
    dc exec -T postgres sh -ec '
        exec psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atqc "$1"
    ' sh "$1"
}

# Use the database clock after the previous workers have stopped. A restored
# volume already contains queue rows, so their mere presence proves nothing.
mark_worker_launch() {
    river_marker=$(worker_query 'SELECT extract(epoch FROM statement_timestamp())') || return 1
    [[ $river_marker =~ ^[0-9]+(\.[0-9]+)?$ ]]
}

wait_for_recovery_database() {
    local deadline=$((SECONDS + recovery_ready_timeout)) ready
    while (( SECONDS < deadline )); do
        ready=$(worker_query 'SELECT 1' 2>/dev/null) || ready=''
        if [[ $ready == 1 ]]; then
            return 0
        fi
        sleep 1
    done
    return 1
}

worker_processes_ready() {
    local service id state
    for service in memberships scheduler geo notifications; do
        id=$(dc ps -q --status running "$service") || return 1
        [[ $id =~ ^[a-f0-9]+$ && $id != "${old_worker_ids[$service]:-}" ]] || return 1
        state=$(docker inspect -f '{{.State.Running}} {{.RestartCount}} {{join .Config.Cmd " "}}' "$id") || return 1
        [[ $state == "true 0 worker $service" ]] || return 1
    done
}

recovery_worker_processes_ready() {
    local service id state
    for service in memberships scheduler geo notifications; do
        id=$(dc ps -q --status running "$service") || return 1
        [[ $id == "${old_worker_ids[$service]:-}" ]] || return 1
        state=$(docker inspect -f '{{.State.Running}} {{join .Config.Cmd " "}}' "$id") || return 1
        [[ $state == "true worker $service" ]] || return 1
    done
}

river_role_queues_ready() {
    local role=$1 threshold=$2 ready expected schema names
    case $role in
        memberships)
            schema=panel; names="'inbound_sync','memberships','memberships_entry_roster'"; expected=3 ;;
        geo)
            schema=panel; names="'geo_sets'"; expected=1 ;;
        notifications)
            schema=panel; names="'notifications'"; expected=1 ;;
        scheduler)
            schema=panel_scheduler; names="'scheduler','scheduler_node_health','scheduler_node_metrics'"; expected=3 ;;
        *) return 1 ;;
    esac
    ready=$(worker_query "SELECT count(*) = $expected FROM $schema.river_queue WHERE name IN ($names) AND updated_at > $threshold") || return 1
    [[ $ready == t ]]
}

river_recovery_queues_ready() {
    local role
    [[ ${recovery_river_marker:-} =~ ^[0-9]+(\.[0-9]+)?$ ]] || return 1
    for role in "${recovery_restarted_worker_roles[@]}"; do
        river_role_queues_ready "$role" "to_timestamp($recovery_river_marker)" || return 1
    done
    for role in "${recovery_existing_worker_roles[@]}"; do
        river_role_queues_ready "$role" "statement_timestamp() - ($river_report_interval_seconds * interval '1 second')" || return 1
    done
}

river_queues_ready() {
    local ready
    [[ ${river_marker:-} =~ ^[0-9]+(\.[0-9]+)?$ ]] || return 1
    ready=$(worker_query "
        SELECT (SELECT count(*) FROM panel.river_queue
                WHERE name IN ('geo_sets','inbound_sync','memberships','memberships_entry_roster','notifications')
                  AND updated_at > to_timestamp($river_marker)) = 5
           AND (SELECT count(*) FROM panel_scheduler.river_queue
                WHERE name IN ('scheduler','scheduler_node_health','scheduler_node_metrics')
                  AND updated_at > to_timestamp($river_marker)) = 3") || return 1
    [[ $ready == t ]]
}

workers_ready() {
    local deadline=$((SECONDS + 90))
    while (( SECONDS < deadline )); do
        if river_queues_ready && worker_processes_ready; then
            return 0
        fi
        sleep 2
    done
    return 1
}
