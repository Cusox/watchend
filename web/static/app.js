let backToTop;

function initBackToTop() {
    backToTop = document.querySelector('.back-to-top');
    if (!backToTop) return;
    backToTop.addEventListener('click', function () {
        window.scrollTo({top: 0, behavior: 'smooth'});
    });
}

window.addEventListener('scroll', function () {
    if (backToTop) backToTop.classList.toggle('visible', window.scrollY > 360);
}, {passive: true});

document.addEventListener('DOMContentLoaded', initBackToTop);

function refreshRepositories() {
    const sort = document.querySelector('.sort-select').value;
    const direction = document.querySelector('.direction-toggle').closest('form').elements.direction.value;
    const searchForm = document.querySelector('.repository-search');
    searchForm.elements.sort.value = sort;
    searchForm.elements.direction.value = direction;
    const search = searchForm.elements.q.value;
    htmx.ajax('GET', '/repositories/cards?sort=' + encodeURIComponent(sort) + '&direction=' + direction + '&q=' + encodeURIComponent(search), {
        target: '#repository-cards',
        swap: 'innerHTML'
    });
}

const watchPlaceholders = {
    github: 'owner/repo',
    docker: 'nginx:alpine or ghcr.io/owner/repo',
    feed: 'https://git.example.com/owner/repo/releases.atom'
};

document.addEventListener('change', function (event) {
    if (event.target.matches('.sort-select')) refreshRepositories();
    if (event.target.matches('.watch-kind')) {
        const input = event.target.form && event.target.form.querySelector('.watch-target-input');
        if (input) input.placeholder = watchPlaceholders[event.target.value] || '';
    }
});

document.addEventListener('click', function (event) {
    const button = event.target.closest('.direction-toggle');
    if (!button) return;
    const form = button.closest('form');
    const direction = form.elements.direction;
    direction.value = direction.value === 'desc' ? 'asc' : 'desc';
    button.textContent = direction.value === 'desc' ? '↓' : '↑';
    button.setAttribute('aria-label', direction.value === 'desc' ? 'Sort descending' : 'Sort ascending');
    refreshRepositories();
});

document.body.addEventListener('htmx:beforeRequest', function (event) {
    const path = event.detail.pathInfo && event.detail.pathInfo.requestPath;
    if (path === '/repositories/sync') {
        document.getElementById('sync-progress').classList.add('active');
    }
});

document.body.addEventListener('htmx:afterSwap', function (event) {
    const target = event.detail.target;
    if (target && (target.id === 'sync-status' || target.closest('#sync-status'))) {
        const running = document.querySelector('#sync-status [data-sync-running="true"]');
        document.getElementById('sync-progress').classList.toggle('active', !!running);
    }
});

function clearSyncProgressOnError(event) {
    const path = event.detail.pathInfo && event.detail.pathInfo.requestPath;
    if (path === '/repositories/sync' || path === '/repositories/sync/status') {
        document.getElementById('sync-progress').classList.remove('active');
    }
}

document.body.addEventListener('htmx:responseError', clearSyncProgressOnError);
document.body.addEventListener('htmx:sendError', clearSyncProgressOnError);

document.body.addEventListener('repositories-updated', refreshRepositories);
